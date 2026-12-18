package plugin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func xhsVideoServer(t *testing.T, video string, requests *atomic.Int32) *scriptInstance {
	t.Helper()
	return openXHSAt(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/sns/web/v1/feed" {
			requests.Add(1)
			fmt.Fprintf(w, `{"code":0,"success":true,"data":{"items":[{"note_card":{"type":"video","title":"test","video":%s}}]}}`, video)
			return
		}
		io.WriteString(w, `{"code":0,"success":true,"data":{}}`)
	}))
}

func TestXHSPlayableQualitiesAndAudio(t *testing.T) {
	var requests atomic.Int32
	s := xhsVideoServer(t, `{"media":{"stream":{
		"EF5":[{"master_url":"https://cdn/silent","backup_urls":["https://cdn/silent2"],"format":"fmp4","height":2160,"audio_bitrate":0,"audio_duration":0,"audio_channels":0},
			{"master_url":"https://cdn/720","height":720,"audio_codec":"aac"},
			{"master_url":"https://cdn/2k","width":1440,"height":2560,"audio_codec":"aac"},
			{"master_url":"https://cdn/4k","backup_urls":["https://cdn/4k","https://cdn/b",{"url":"https://cdn/b"}],"height":2160,"audio_codec":"aac","audio_channels":2}],
		"EF4":[{"master_url":"https://cdn/1080","width":1080,"height":1920,"audio_codec":"aac"},
			{"master_url":"https://cdn/1080-low","height":1080,"audio_codec":"opus"},
			{"master_url":"https://cdn/no-audio","height":480,"audio_bitrate":"0"}],
		"av1":[{"master_url":"https://cdn/8k","height":4320,"audio_codec":"eac3"}]
	}}}`, &requests)
	ctx := t.Context()
	st, err := s.ResolvePlayable(ctx, "xhs:a", "")
	if err != nil {
		t.Fatal(err)
	}
	if st.StreamURL != "https://cdn/4k" || len(st.Lines) != 4 {
		t.Fatalf("stream=%+v", st)
	}
	if !slices.Equal(st.Lines[0].BackupURLs, []string{"https://cdn/b"}) {
		t.Fatalf("backup=%v", st.Lines[0].BackupURLs)
	}
	seen := map[string]bool{}
	for i, want := range []string{"4K", "2K", "1080P", "720P"} {
		line := st.Lines[i]
		if line.Label != want || line.ProviderID == "" || seen[line.ProviderID] {
			t.Fatalf("line %d: %+v", i, line)
		}
		seen[line.ProviderID] = true
		selected, err := s.ResolvePlayable(ctx, "xhs:a", line.ProviderID)
		if err != nil || selected.StreamURL != line.URL || selected.Label != want || selected.ProviderID != line.ProviderID {
			t.Fatalf("select %s: %+v, %v", want, selected, err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("feed calls=%d", requests.Load())
	}
}

func TestXHSAudioFallbacks(t *testing.T) {
	for _, tc := range []struct{ name, video, want string }{
		{"legacy", `{"stream":{"h264":[{"height":720,"backupUrls":[{"url":"https://cdn/legacy"}]}]}}`, "https://cdn/legacy"},
		{"prefer confirmed audio", `{"stream":{"h265":[{"height":2160,"master_url":"https://cdn/unknown"}],"h264":[{"height":1080,"master_url":"https://cdn/aac","audio_codec":"AAC"}]}}`, "https://cdn/aac"},
		{"muxed fmp4", `{"stream":{"EF5":[{"format":"fmp4","audio_codec":"aac","audio_channels":2,"master_url":"https://cdn/muxed"}]}}`, "https://cdn/muxed"},
		{"same quality", `{"stream":{"EF5":[{"height":720,"audio_codec":"aac","master_url":"https://cdn/hevc"}],"EF4":[{"height":720,"audio_codec":"aac","master_url":"https://cdn/avc"}]}}`, "https://cdn/avc"},
		{"prefer compatible video", `{"stream":{"EF6":[{"height":2160,"audio_codec":"aac","master_url":"https://cdn/av1"}],"EF7":[{"height":1440,"audio_codec":"ac-4","master_url":"https://cdn/ac4"}],"EF5":[{"height":1080,"audio_codec":"aac","master_url":"https://cdn/hevc"}]}}`, "https://cdn/hevc"},
		{"origin", `{"consumer":{"origin_video_key":"original"},"stream":{"EF5":[{"master_url":"https://cdn/no","audio_channels":0}]}}`, "https://sns-video-qc.xhscdn.com/original"},
		{"silent only", `{"stream":{"EF5":[{"master_url":"https://cdn/no","audio_duration":0}]}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := xhsVideoServer(t, tc.video, new(atomic.Int32))
			st, err := s.ResolvePlayable(t.Context(), "xhs:test", "")
			if st.StreamURL != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("stream=%+v, err=%v", st, err)
			}
		})
	}
}

func TestXHSCatalogStreamDoesNotWaitForDetail(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := openXHSAt(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/sns/web/v1/homefeed":
			io.WriteString(w, `{"code":0,"success":true,"data":{"items":[{"id":"abc","note_card":{"type":"video","video":{"origin_video_key":"preview"}}}]}}`)
		case "/api/sns/web/v1/feed":
			if calls.Add(1) == 1 {
				close(started)
			}
			<-release
			io.WriteString(w, `{"code":0,"success":true,"data":{"items":[{"note_card":{"type":"video","title":"full","video":{"origin_video_key":"detail"}}}]}}`)
		default:
			io.WriteString(w, `{"code":0,"success":true,"data":{}}`)
		}
	}))
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pg, err := s.BrowseCatalog(ctx, BrowseQuery{Kind: "explore", Page: 1})
	if err != nil || len(pg.Cards) != 1 {
		t.Fatalf("page: %+v, %v", pg, err)
	}
	id := pg.Cards[0].ID
	done := make(chan error, 1)
	go func() {
		d, err := s.Detail(ctx, id)
		if err == nil && d.Card.Title != "full" {
			err = fmt.Errorf("wrong title %q", d.Card.Title)
		}
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("detail request missing")
	}
	for _, key := range []string{"preview", "detail"} {
		st, err := s.ResolvePlayable(ctx, id, "")
		if err != nil || st.StreamURL != "https://sns-video-qc.xhscdn.com/"+key {
			t.Fatalf("%s: %+v, %v", key, st, err)
		}
		if key == "preview" {
			unblock()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("feed calls=%d", calls.Load())
	}
}

func TestXHSCanceledLoadReleasesNote(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := openXHSAt(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/sns/web/v1/feed" {
			io.WriteString(w, `{"code":0,"success":true,"data":{}}`)
			return
		}
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		io.WriteString(w, `{"code":0,"success":true,"data":{"items":[{"note_card":{"type":"video","video":{"origin_video_key":"next"}}}]}}`)
	}))
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	preload, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { _, err := s.ResolveEpisode(preload, "xhs:next"); done <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("preload did not start")
	}
	stop()
	if err := <-done; err == nil {
		t.Fatal("canceled preload succeeded")
	}
	if _, err := s.ResolvePlayable(ctx, "xhs:next", ""); err != nil || calls.Load() != 2 {
		t.Fatalf("after cancel: %v, feed calls=%d", err, calls.Load())
	}
}

func TestXHSNoteCacheEvictsLeastRecentlyUsed(t *testing.T) {
	var calls atomic.Int32
	s := xhsVideoServer(t, `{"origin_video_key":"clip"}`, &calls)
	open := func(i int) {
		t.Helper()
		if _, err := s.ResolvePlayable(t.Context(), fmt.Sprintf("xhs:%d", i), ""); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 40 {
		open(i)
	}
	open(0)
	open(40)
	open(0)
	if calls.Load() != 41 {
		t.Fatalf("recent note evicted: %d calls", calls.Load())
	}
	open(1)
	if calls.Load() != 42 {
		t.Fatalf("oldest note retained: %d calls", calls.Load())
	}
}

func TestXHSFailedLoadCanRetry(t *testing.T) {
	var calls atomic.Int32
	s := openXHSAt(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/sns/web/v1/feed" && calls.Add(1) > 1 {
			io.WriteString(w, `{"code":0,"success":true,"data":{"items":[{"note_card":{"type":"video","video":{"origin_video_key":"retry"}}}]}}`)
			return
		}
		io.WriteString(w, `{"code":0,"success":true,"data":{}}`)
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := s.Detail(ctx, "xhs:retry"); err == nil {
		t.Fatal("empty response accepted")
	}
	st, err := s.ResolvePlayable(ctx, "xhs:retry", "")
	if err != nil || st.StreamURL != "https://sns-video-qc.xhscdn.com/retry" || calls.Load() != 2 {
		t.Fatalf("retry: %+v %v, feed calls=%d", st, err, calls.Load())
	}
}

func TestXHSConcurrentOpenAndRevisit(t *testing.T) {
	var requests atomic.Int32
	s := xhsVideoServer(t, `{"stream":{"h264":[{"height":720,"master_url":"https://cdn/a"}]}}`, &requests)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := s.Detail(ctx, "xhs:warm"); err != nil {
		t.Fatal(err)
	}
	requests.Store(0)
	errs := make(chan error, 2)
	go func() { _, err := s.Detail(ctx, "xhs:a:one"); errs <- err }()
	go func() { _, err := s.ResolvePlayable(ctx, "xhs:a:two", ""); errs <- err }()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ResolveEpisode(ctx, "xhs:b"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveLine(ctx, "xhs:a"); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 {
		t.Fatalf("A/B/A made %d feed calls", requests.Load())
	}
	if err := s.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Detail(ctx, "xhs:a"); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 3 {
		t.Fatalf("stale account data after logout: %d calls", requests.Load())
	}
}
