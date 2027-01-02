package media

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func liveTimelinePlaylist(seq int, epoch string, durations ...string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:%d\n", seq)
	if epoch != "" {
		fmt.Fprintf(&out, "#EXT-X-DISCONTINUITY-SEQUENCE:%s\n", epoch)
	}
	for i, dur := range durations {
		fmt.Fprintf(&out, "#EXTINF:%s,\nhttp://127.0.0.1/s/token/seg.ts?identity=%d\n", dur, seq+i)
	}
	return out.String()
}

func liveTimelineSegments(t *testing.T, text string) []subtitleSegment {
	t.Helper()
	segments, child, err := parseSubtitlePlaylist("http://127.0.0.1/stream.m3u8", text)
	if err != nil || child != "" {
		t.Fatalf("parse fixture: child=%q err=%v", child, err)
	}
	return segments
}

const liveTimelineFMP4Map = `#EXT-X-MAP:URI="http://127.0.0.1/s/token/init.mp4?signature=stable",BYTERANGE="1024@0"`

func liveTimelineFMP4Playlist(seq int, epoch, initTag string, durations ...string) string {
	text := strings.ReplaceAll(liveTimelinePlaylist(seq, epoch, durations...), "seg.ts", "seg.m4s")
	return strings.Replace(text, "#EXTINF:", initTag+"\n#EXTINF:", 1)
}

func TestLiveHLSTimelineFMP4NativeOriginAndRetainedSegments(t *testing.T) {
	for _, suffix := range []string{".m4s", ".mp4", ""} {
		t.Run("suffix="+suffix, func(t *testing.T) {
			playlist := func(seq int) string {
				text := liveTimelineFMP4Playlist(seq, "7", liveTimelineFMP4Map, strings.Fields(strings.Repeat("2 ", 15))...)
				return strings.ReplaceAll(text, "seg.m4s", "seg"+suffix)
			}
			initial, late := playlist(400), playlist(405)
			route := &proxyRoute{cachedBody: []byte(initial)}
			clock, d := route.prepareSubtitleTimelineWithDiagnostics("http://127.0.0.1/stream.m3u8", false)
			if clock == nil || d.Mode != "shared_pending" || d.Reason != "native_origin_pending" || clock.snapshot().Ready {
				t.Fatalf("15-segment fMP4 preflight did not install a pending clock: %+v", d)
			}
			fresh := liveTimelineSegments(t, late)
			if ready, err := clock.align(fresh, late); ready || err != nil {
				t.Fatalf("late ASR window chose the origin: %v %v", ready, err)
			}
			route.observeNativeSubtitleTimeline(httptest.NewRequest(http.MethodGet, "http://127.0.0.1/stream.m3u8", nil), initial)
			if d = clock.diagnostics(); d.Mode != "shared_ready" || d.Reason != "" || d.SegmentCount != 15 || d.FirstSeq == nil || *d.FirstSeq != 400 {
				t.Fatalf("native fMP4 response was rejected: %+v", d)
			}
			if ready, err := clock.align(fresh, late); !ready || err != nil || fresh[0].start != 10*time.Second {
				t.Fatalf("late fMP4 window not mapped to playback: %v %v start=%s", ready, err, fresh[0].start)
			}
			merged := clock.segments(1500*time.Millisecond, fresh)
			if len(merged) != 20 || merged[0].seq != 400 || merged[0].start != 0 || merged[19].seq != 419 {
				t.Fatalf("native early fMP4 metadata was not retained: %+v", merged)
			}
			for i, seg := range merged {
				if seg.seq != int64(400+i) || seg.start != time.Duration(i)*2*time.Second || seg.init != fresh[0].init {
					t.Fatalf("fMP4 metadata changed its time or init identity: %+v", seg)
				}
			}
			wrong := append([]subtitleSegment(nil), fresh...)
			wrong[0].init.url += "different"
			if got := clock.segments(0, wrong); got != nil {
				t.Fatal("metadata merge ignored a different initialization resource")
			}
		})
	}
}

func TestLiveHLSTimelineFMP4SignedProxyURLs(t *testing.T) {
	const baseURL = "http://127.0.0.1/stream.m3u8"
	base, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	route := &proxyRoute{sourcePrivate: true}
	playlist := func(seq int, leaf string) string {
		text := liveTimelineFMP4Playlist(seq, "", liveTimelineFMP4Map, strings.Fields(strings.Repeat("2 ", 15))...)
		text = strings.ReplaceAll(text, "seg.m4s", leaf)
		return route.rewriteM3U8(text, base, "127.0.0.1:1234", "fixture-route")
	}
	for _, leaf := range []string{"seg.m4s", "seg.mp4", "opaque"} {
		t.Run(leaf, func(t *testing.T) {
			initial, late := playlist(400, leaf), playlist(405, leaf)
			clock := newLiveHLSTimeline()
			clock.observe(initial, baseURL)
			segments := liveTimelineSegments(t, late)
			if leaf == "opaque" && !strings.Contains(segments[0].url, "/seg.ts?u=") {
				t.Fatal("fixture missed the real proxy fallback for opaque upstream URLs")
			}
			if ready, err := clock.align(segments, late); !ready || err != nil || segments[0].start != 10*time.Second {
				t.Fatalf("signed proxy fMP4 did not align: %v %v %+v", ready, err, clock.diagnostics())
			}
			if retained := clock.segments(1500*time.Millisecond, segments); len(retained) != 20 || retained[0].seq != 400 {
				t.Fatalf("signed proxy lost early playback metadata: %+v", retained)
			}
			for name, resource := range map[string]string{"media": segments[0].url, "init": segments[0].init.url} {
				// Changing only the wrapper signature must still fail identity,
				// although its encoded target and inferred format are unchanged.
				changed := strings.Replace(late, resource, strings.Replace(resource, "&s=", "&s=changed-", 1), 1)
				wantReason := "segment_identity"
				if name == "init" {
					wantReason = "init_identity"
				}
				if ready, err := clock.align(liveTimelineSegments(t, changed), changed); ready || err == nil || clock.diagnostics().Reason != wantReason {
					t.Fatalf("proxy %s signature lost its identity: %v %v %+v", name, ready, err, clock.diagnostics())
				}
			}
			if leaf == "opaque" {
				changed := playlist(405, "seg.ts")
				if ready, err := clock.align(liveTimelineSegments(t, changed), changed); ready || !errors.Is(err, errLiveHLSFormat) || clock.diagnostics().Reason != "segment_format" {
					t.Fatalf("an explicit TS source bypassed the fMP4 contract: %v %v %+v", ready, err, clock.diagnostics())
				}
			}
		})
	}
}

func TestLiveHLSTimelineFMP4ProxyFallbackRequiresExactWrapper(t *testing.T) {
	const wrapper = "http://127.0.0.1:1234/s/fixture-route/seg.ts"
	opaque := base64.RawURLEncoding.EncodeToString([]byte("https://fixture.invalid/media/opaque?sequence=400"))
	ts := base64.RawURLEncoding.EncodeToString([]byte("https://fixture.invalid/media/real.ts?sequence=400"))
	for name, tc := range map[string]struct{ rawURL, ext string }{
		"opaque proxy target": {wrapper + "?u=" + opaque + "&s=fixture", ""},
		"explicit TS target":  {wrapper + "?u=" + ts + "&s=fixture", ".ts"},
		"invalid base64":      {wrapper + "?u=not:base64&s=fixture", ".ts"},
		"missing target":      {wrapper + "?s=fixture", ".ts"},
		"empty target":        {wrapper + "?u=&s=fixture", ".ts"},
		"missing signature":   {wrapper + "?u=" + opaque, ".ts"},
		"empty signature":     {wrapper + "?u=" + opaque + "&s=", ".ts"},
		"other path":          {strings.Replace(wrapper, "/s/", "/other/", 1) + "?u=" + opaque + "&s=fixture", ".ts"},
		"nested path":         {strings.Replace(wrapper, "/seg.ts", "/nested/seg.ts", 1) + "?u=" + opaque + "&s=fixture", ".ts"},
		"empty route":         {strings.Replace(wrapper, "fixture-route", "", 1) + "?u=" + opaque + "&s=fixture", ".ts"},
		"external host":       {strings.Replace(wrapper, "127.0.0.1:1234", "fixture.invalid", 1) + "?u=" + opaque + "&s=fixture", ".ts"},
		"duplicate target":    {wrapper + "?u=" + opaque + "&u=" + opaque + "&s=fixture", ".ts"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := liveHLSMediaExt(tc.rawURL); got != tc.ext {
				t.Fatalf("unexpected proxy capability interpretation: got %q want %q", got, tc.ext)
			}
			text := liveTimelineFMP4Playlist(400, "", liveTimelineFMP4Map, "2")
			text = strings.Replace(text, "http://127.0.0.1/s/token/seg.m4s?identity=400", tc.rawURL, 1)
			segments := liveTimelineSegments(t, text)
			_, reason, err := liveHLSEpochDiagnostic(text, segments)
			if tc.ext == "" {
				if err != nil || segments[0].url != tc.rawURL {
					t.Fatalf("opaque proxy rejected or identity rewritten: reason=%s err=%v", reason, err)
				}
			} else if !errors.Is(err, errLiveHLSFormat) || reason != "segment_format" {
				t.Fatalf("non-proxy/explicit TS query granted opaque capability: reason=%s err=%v", reason, err)
			}
		})
	}
}

func TestLiveHLSTimelineFMP4RejectsChangedInitAndMixedFormats(t *testing.T) {
	initial := liveTimelineFMP4Playlist(40, "3", liveTimelineFMP4Map, "2", "2", "2")
	next := liveTimelineFMP4Playlist(41, "3", liveTimelineFMP4Map, "2", "2")
	changedMap := strings.Replace(liveTimelineFMP4Map, "init.mp4", "init-other.mp4", 1)
	for name, tc := range map[string]struct{ text, reason string }{
		"same seq changed init URI": {strings.Replace(next, liveTimelineFMP4Map, changedMap, 1), "init_identity"},
		"changed init signature":    {strings.Replace(next, "signature=stable", "signature=renewed", 1), "init_identity"},
		"changed init length":       {strings.Replace(next, "1024@0", "2048@0", 1), "init_identity"},
		"changed init offset":       {strings.Replace(next, "1024@0", "1024@1024", 1), "init_identity"},
		"removed init range":        {strings.Replace(next, `,BYTERANGE="1024@0"`, "", 1), "init_identity"},
		"mid window changed map":    {strings.Replace(next, "identity=41\n", "identity=41\n"+changedMap+"\n", 1), "init_identity"},
		"trailing changed map":      {next + changedMap + "\n", "init_identity"},
		"TS before fMP4":            {strings.Replace(strings.Replace(next, liveTimelineFMP4Map+"\n", "", 1), "identity=41\n", "identity=41\n"+liveTimelineFMP4Map+"\n", 1), "segment_format"},
		"explicit TS after map":     {strings.Replace(next, "seg.m4s?identity=42", "seg.ts?identity=42", 1), "segment_format"},
		"switch to TS":              {liveTimelinePlaylist(41, "3", "2", "2"), "segment_format"},
	} {
		t.Run(name, func(t *testing.T) {
			clock := newLiveHLSTimeline()
			clock.observe(initial, "http://127.0.0.1/stream.m3u8")
			segments := liveTimelineSegments(t, tc.text)
			before := append([]subtitleSegment(nil), segments...)
			if ready, err := clock.align(segments, tc.text); ready || err == nil || clock.diagnostics().Reason != tc.reason {
				t.Fatalf("changed fMP4 contract accepted: %v %v %+v", ready, err, clock.diagnostics())
			}
			for i := range segments {
				if segments[i] != before[i] {
					t.Fatal("failed initialization check partly moved the playlist")
				}
			}
			if state := clock.snapshot(); state.FirstSeq != 40 || state.Start != 0 || state.End != 6*time.Second || len(clock.entries) != 3 {
				t.Fatalf("rejection replaced native metadata: %+v", state)
			}
			clock.observe(tc.text, "http://127.0.0.1/stream.m3u8")
			if state := clock.snapshot(); state.Err == nil || state.FirstSeq != 40 {
				t.Fatalf("native change invented another origin: %+v", state)
			}
			if ready, err := clock.align(liveTimelineSegments(t, initial), initial); ready || err == nil {
				t.Fatal("native init change was not a persistent rejection")
			}
		})
	}
	t.Run("TS cannot become fMP4", func(t *testing.T) {
		clock := newLiveHLSTimeline()
		clock.observe(liveTimelinePlaylist(40, "3", "2", "2", "2"), "http://127.0.0.1/stream.m3u8")
		if ready, err := clock.align(liveTimelineSegments(t, next), next); ready || !errors.Is(err, errLiveHLSChanged) || clock.diagnostics().Reason != "segment_format" {
			t.Fatalf("TS switched format inside its playback epoch: %v %v %+v", ready, err, clock.diagnostics())
		}
	})
}

func TestLiveHLSTimelineFMP4RepeatedMapAndVariableByteRanges(t *testing.T) {
	const header = "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:%d\n" + liveTimelineFMP4Map + "\n"
	const resource = "http://127.0.0.1/s/token/media.mp4?signature=stable"
	initial := fmt.Sprintf(header, 400) + "#EXTINF:1.25,\n#EXT-X-BYTERANGE:100@4096\n" + resource + "\n" +
		"#EXTINF:2.75,\n#EXT-X-BYTERANGE:200\n" + resource + "\n" +
		liveTimelineFMP4Map + "\n#EXTINF:0.5,\n#EXT-X-BYTERANGE:300\n" + resource + "\n"
	next := fmt.Sprintf(header, 402) + "#EXTINF:0.5,\n#EXT-X-BYTERANGE:300@4396\n" + resource + "\n" +
		"#EXTINF:3.125,\n#EXT-X-BYTERANGE:400\n" + resource + "\n" +
		"#EXTINF:0.875,\n#EXT-X-BYTERANGE:500\n" + resource + "\n"
	clock := newLiveHLSTimeline()
	clock.observe(initial, "http://127.0.0.1/stream.m3u8")
	if state := clock.snapshot(); !state.Ready || state.Err != nil {
		t.Fatalf("identical repeated MAP rejected: %+v", state)
	}
	segments := liveTimelineSegments(t, next)
	if ready, err := clock.align(segments, next); !ready || err != nil || segments[0].start != 4*time.Second || segments[2].start != 7625*time.Millisecond {
		t.Fatalf("ranged variable duration fMP4 mapping failed: %v %v %+v", ready, err, segments)
	}
	merged := clock.segments(1500*time.Millisecond, segments)
	if len(merged) != 4 || merged[0].seq != 401 || merged[0].start != 1250*time.Millisecond || merged[0].byteRange != "bytes=4196-4395" || merged[3].byteRange != "bytes=5096-5595" {
		t.Fatalf("same-file range identities or retained timings changed: %+v", merged)
	}
	for name, changed := range map[string]string{
		"range":           strings.Replace(next, "300@4396", "300@4397", 1),
		"duration":        strings.Replace(next, "#EXTINF:0.5,", "#EXTINF:0.6,", 1),
		"media signature": strings.ReplaceAll(next, "media.mp4?signature=stable", "media.mp4?signature=renewed"),
	} {
		t.Run(name, func(t *testing.T) {
			if ready, err := clock.align(liveTimelineSegments(t, changed), changed); ready || !errors.Is(err, errLiveHLSTimeline) || clock.diagnostics().Reason != "segment_identity" {
				t.Fatalf("same-file overlap identity changed: %v %v %+v", ready, err, clock.diagnostics())
			}
		})
	}
}

func TestLiveHLSTimelineFMP4SourceTFDTDoesNotSetMetadataOrigin(t *testing.T) {
	cfg := &fmp4AudioConfig{objectTypeIndication: 0x40, sampleRate: 48000, channels: 2, samplesPerFrame: 1024, asc: []byte{0x11, 0x90}}
	for _, sourceSeconds := range []int64{731, 42000} {
		// Synthetic samples exercise container timing only, not AAC decoding.
		file := subtitleAudioFile(buildAudioTrak(2, cfg), cfg.sampleRate, []fMP4Sample{{DTS: sourceSeconds * 48000, Dur: 1024, Data: []byte{0x11, 0x22}}})
		fragmentAt := subtitleBox(file, 0, "moof").offset
		init, fragment := file[:fragmentAt], file[fragmentAt:]
		meta, err := ParseInitTrack(init)
		if err != nil {
			t.Fatal(err)
		}
		samples, err := ParseMoofSegment(fragment, meta)
		if err != nil || len(samples) != 1 || samples[0].DTS != sourceSeconds*48000 {
			t.Fatalf("nonzero synthetic source tfdt missing: %v %+v", err, samples)
		}
		decodedFile, offset, err := subtitleFragmentAudio(init, fragment)
		if err != nil || offset != 0 {
			t.Fatalf("existing fragment path failed: %v offset=%s", err, offset)
		}
		normalizedMeta, err := ParseInitTrack(decodedFile)
		if err != nil {
			t.Fatal(err)
		}
		normalized, err := ParseMoofSegment(decodedFile[subtitleBox(decodedFile, 0, "moof").offset:], normalizedMeta)
		if err != nil || len(normalized) != 1 || normalized[0].DTS != 0 {
			t.Fatalf("existing fragment normalization changed: %v %+v", err, normalized)
		}
		if _, _, err := subtitleFragmentAudio(nil, fragment); err == nil {
			t.Fatal("MAP declaration bypassed initialization byte validation")
		}
		if _, _, err := subtitleFragmentAudio(init, []byte("not an fMP4 fragment")); err == nil {
			t.Fatal("MAP declaration bypassed fragment byte validation")
		}
		clock := newLiveHLSTimeline()
		clock.observe(liveTimelineFMP4Playlist(400, "", liveTimelineFMP4Map, strings.Fields(strings.Repeat("2 ", 15))...), "http://127.0.0.1/stream.m3u8")
		next := liveTimelineFMP4Playlist(405, "", liveTimelineFMP4Map, "2", "2")
		segments := liveTimelineSegments(t, next)
		if ready, err := clock.align(segments, next); !ready || err != nil || segments[0].start != 10*time.Second || clock.snapshot().FirstSeq != 400 {
			t.Fatalf("source tfdt influenced metadata: source=%d ready=%v err=%v %+v", sourceSeconds, ready, err, segments)
		}
	}
}

func TestLiveHLSTimelineOriginMustComeFromNativeResponse(t *testing.T) {
	clock := newLiveHLSTimeline()
	text := liveTimelinePlaylist(405, "", "2", "2", "2")
	segments := liveTimelineSegments(t, text)
	if ready, err := clock.align(segments, text); ready || err != nil || clock.snapshot().Ready {
		t.Fatalf("subtitle request chose an origin: ready=%v err=%v state=%+v", ready, err, clock.snapshot())
	}
	route := &proxyRoute{}
	route.subtitleTimeline.Store(clock)
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/stream.m3u8", nil)
	request.Header.Set(subtitleAudioHeader, "1")
	route.observeNativeSubtitleTimeline(request, text)
	request.Header.Del(subtitleAudioHeader)
	request.Method = http.MethodHead
	route.observeNativeSubtitleTimeline(request, text)
	request.Method = http.MethodGet
	route.observeNativeSubtitleTimeline(request, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nchild.m3u8\n")
	if clock.snapshot().Ready {
		t.Fatal("subtitle, HEAD or master response chose an origin")
	}
	route.observeNativeSubtitleTimeline(request, liveTimelinePlaylist(400, "", "2", "2", "2", "2", "2", "2", "2", "2"))
	if ready, err := clock.align(segments, text); !ready || err != nil || segments[0].start != 10*time.Second {
		t.Fatalf("last three segments mapped to the live edge rather than playback: ready=%v err=%v start=%s", ready, err, segments[0].start)
	}
	if state := clock.snapshot(); state.FirstSeq != 400 || !state.Ready || state.Err != nil {
		t.Fatalf("native origin changed: %+v", state)
	}
}

func TestLiveHLSTimelineVariableDurationsAndSlidingWindows(t *testing.T) {
	clock := newLiveHLSTimeline()
	clock.observe(liveTimelinePlaylist(100, "7", "1.25", "2.75", "0.5"), "http://127.0.0.1/stream.m3u8")
	next := liveTimelinePlaylist(102, "7", "0.5", "3.125", "0.875")
	segments := liveTimelineSegments(t, next)
	if ready, err := clock.align(segments, next); !ready || err != nil || segments[0].start != 4*time.Second || segments[2].start != 7625*time.Millisecond {
		t.Fatalf("variable durations lost their shared origin: ready=%v err=%v segments=%+v", ready, err, segments)
	}
	// The actual player's refresh can continue from an overlap previously read
	// by its subtitle consumer, but cannot change the first playback origin.
	clock.observe(liveTimelinePlaylist(104, "7", "0.875", "1"), "http://127.0.0.1/stream.m3u8")
	state := clock.snapshot()
	if state.Err != nil || state.FirstSeq != 100 || state.Start != 7625*time.Millisecond || state.End != 9500*time.Millisecond {
		t.Fatalf("sliding playlist reset the clock: %+v", state)
	}
}

func TestLiveHLSTimelineRejectsUnprovenMappings(t *testing.T) {
	initial := liveTimelinePlaylist(40, "3", "2", "2", "2")
	for name, text := range map[string]string{
		"no overlap":       liveTimelinePlaylist(100, "3", "2", "2"),
		"changed epoch":    liveTimelinePlaylist(41, "4", "2", "2"),
		"changed url":      strings.ReplaceAll(liveTimelinePlaylist(41, "3", "2", "2"), "identity=41", "identity=other"),
		"changed range":    strings.Replace(liveTimelinePlaylist(41, "3", "2", "2"), "#EXTINF:2,", "#EXTINF:2,\n#EXT-X-BYTERANGE:400@100", 1),
		"changed duration": liveTimelinePlaylist(41, "3", "3", "2"),
		"discontinuity":    strings.Replace(liveTimelinePlaylist(41, "3", "2", "2"), "#EXTINF:2,", "#EXT-X-DISCONTINUITY\n#EXTINF:2,", 1),
		"fmp4 without map": strings.ReplaceAll(liveTimelinePlaylist(41, "3", "2", "2"), "seg.ts", "seg.m4s"),
	} {
		t.Run(name, func(t *testing.T) {
			clock := newLiveHLSTimeline()
			clock.observe(initial, "http://127.0.0.1/stream.m3u8")
			segments := liveTimelineSegments(t, text)
			before := append([]subtitleSegment(nil), segments...)
			if ready, err := clock.align(segments, text); ready || err == nil {
				t.Fatalf("unproven mapping accepted: ready=%v err=%v", ready, err)
			}
			for i := range segments {
				if segments[i] != before[i] {
					t.Fatal("failed alignment partly changed the playlist")
				}
			}
			if state := clock.snapshot(); state.FirstSeq != 40 || state.Start != 0 || state.End != 6*time.Second {
				t.Fatalf("rejection reset playback origin: %+v", state)
			}
		})
	}
}

func TestLiveHLSTimelineNativeLostOverlapStaysRejected(t *testing.T) {
	clock := newLiveHLSTimeline()
	clock.observe(liveTimelinePlaylist(40, "", "2", "2"), "http://127.0.0.1/stream.m3u8")
	clock.observe(liveTimelinePlaylist(90, "", "2", "2"), "http://127.0.0.1/stream.m3u8")
	text := liveTimelinePlaylist(40, "", "2", "2")
	if ready, err := clock.align(liveTimelineSegments(t, text), text); ready || err == nil || clock.snapshot().FirstSeq != 40 {
		t.Fatal("lost overlap silently adopted another native epoch")
	}
}

func TestLiveHLSTimelineInstallationIsLimitedToOrdinaryNativeHLS(t *testing.T) {
	plain := liveTimelinePlaylist(400, "", "2", "2")
	for name, route := range map[string]*proxyRoute{
		"custom playlist":  {playlist: func(http.ResponseWriter, *http.Request) {}},
		"flv":              {flv: &flvPlan{}},
		"dash":             {dash: &dashPlan{}},
		"sabr":             {sabr: &sabrPlan{}},
		"split":            {split: &hlsSplit{}},
		"remux":            {hevcRemux: &tsFMP4Plan{}},
		"transformed":      {responseTransform: &ResponseTransform{}},
		"fmp4 without map": {cachedBody: []byte(strings.ReplaceAll(plain, "seg.ts", "seg.m4s"))},
	} {
		t.Run(name, func(t *testing.T) {
			if clock := route.prepareSubtitleTimeline("http://127.0.0.1/stream.m3u8", false); clock != nil || route.subtitleTimeline.Load() != nil {
				t.Fatal("unsupported clock contract was installed")
			}
		})
	}
	if clock := (*proxyRoute)(nil).prepareSubtitleTimeline("http://127.0.0.1/stream.m3u8", false); clock != nil {
		t.Fatal("nil route was installed")
	}
	for _, tc := range []struct {
		source string
		vod    bool
	}{{"http://127.0.0.1/stream.m3u8", true}, {"http://127.0.0.1/stream.mp4", false}} {
		route := &proxyRoute{}
		if clock := route.prepareSubtitleTimeline(tc.source, tc.vod); clock != nil {
			t.Fatal("VOD or non-HLS clock was installed")
		}
	}
	route := &proxyRoute{cachedBody: []byte(plain)}
	if clock := route.prepareSubtitleTimeline("http://127.0.0.1/stream.m3u8", false); clock == nil || clock.snapshot().Ready {
		t.Fatal("ordinary TS preflight must install a pending, not initialized, clock")
	}
}

func TestLiveHLSTimelineHistoryIsBounded(t *testing.T) {
	for format, playlist := range map[string]func(int) string{
		"TS":   func(seq int) string { return liveTimelinePlaylist(seq, "", "1", "1") },
		"fMP4": func(seq int) string { return liveTimelineFMP4Playlist(seq, "", liveTimelineFMP4Map, "1", "1") },
	} {
		t.Run(format, func(t *testing.T) {
			clock := newLiveHLSTimeline()
			clock.observe(playlist(1), "http://127.0.0.1/stream.m3u8")
			for seq := 2; seq < 1000; seq++ {
				text := playlist(seq)
				if ready, err := clock.align(liveTimelineSegments(t, text), text); !ready || err != nil {
					t.Fatalf("seq %d: %v %v", seq, ready, err)
				}
			}
			if len(clock.entries) > liveHLSTimelineKeep || clock.snapshot().FirstSeq != 1 {
				t.Fatalf("unbounded history or moved origin: %d %+v", len(clock.entries), clock.snapshot())
			}
			if format == "fMP4" {
				changed := strings.Replace(playlist(1000), "signature=stable", "signature=renewed", 1)
				if ready, err := clock.align(liveTimelineSegments(t, changed), changed); ready || !errors.Is(err, errLiveHLSChanged) || clock.diagnostics().Reason != "init_identity" {
					t.Fatalf("eviction forgot the original initialization resource: %v %v %+v", ready, err, clock.diagnostics())
				}
			}
		})
	}
}

func TestLiveHLSTimelineRetainsOriginalPlaybackSegments(t *testing.T) {
	clock := newLiveHLSTimeline()
	clock.observe(liveTimelinePlaylist(400, "", "2", "2", "2", "2", "2", "2", "2", "2"), "http://127.0.0.1/stream.m3u8")
	text := liveTimelinePlaylist(403, "", "2", "2", "2", "2", "2", "2", "2", "2")
	fresh := liveTimelineSegments(t, text)
	if ready, err := clock.align(fresh, text); !ready || err != nil {
		t.Fatalf("late subtitle window did not align: %v %v", ready, err)
	}
	merged := clock.segments(1500*time.Millisecond, fresh)
	if len(merged) != 11 || merged[0].seq != 400 || merged[0].start != 0 || merged[len(merged)-1].seq != 410 {
		t.Fatalf("early playback metadata was replaced by live-edge silence: %+v", merged)
	}
	for i, seg := range merged {
		if seg.seq != int64(400+i) || seg.start != time.Duration(i)*2*time.Second {
			t.Fatalf("metadata merge duplicated or reordered a segment: %+v", merged)
		}
	}
	if later := clock.segments(6*time.Second, fresh); len(later) != 8 || later[0].seq != 403 {
		t.Fatalf("metadata prior to requested time was returned: %+v", later)
	}
	wrong := append([]subtitleSegment(nil), fresh...)
	wrong[0].url += "different"
	if got := clock.segments(0, wrong); got != nil {
		t.Fatal("unverified identity accepted during merge")
	}
}

func TestLiveHLSTimelineProxyObservesOnlyServedPlayerMedia(t *testing.T) {
	var window atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".m3u8") {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			seq := 400 + int(window.Load())
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:%d\n", seq)
			for i := seq; i < 408; i++ {
				fmt.Fprintf(w, "#EXTINF:2,\nseg%d.ts\n", i)
			}
			return
		}
		_, _ = w.Write([]byte("plain ts fixture"))
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	source, release, err := localProxy.registerOptions(ctx, server.URL+"/live.m3u8", StreamOptions{Client: server.Client()}, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	route := localProxy.routeOf(source)
	clock := route.prepareSubtitleTimeline(source, false)
	if clock == nil || clock.snapshot().Ready {
		t.Fatal("preflight became playback origin or ordinary TS HLS was not installed")
	}
	get := func(subtitle bool) string {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			t.Fatal(err)
		}
		if subtitle {
			request.Header.Set(subtitleAudioHeader, "1")
		}
		response, err := subtitleProxyClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("playlist response %d %v", response.StatusCode, err)
		}
		return string(data)
	}
	window.Store(5)
	late := get(true)
	if clock.snapshot().Ready {
		t.Fatal("subtitle GET stole preflight's playback origin")
	}
	// First ordinary GET receives the cached full window actually handed to
	// the native player, not the newer subtitle window.
	_ = get(false)
	segments := liveTimelineSegments(t, late)
	if ready, err := clock.align(segments, late); !ready || err != nil || segments[0].start != 10*time.Second || clock.snapshot().FirstSeq != 400 {
		t.Fatalf("cached native origin not shared: ready=%v err=%v segments=%+v state=%+v", ready, err, segments, clock.snapshot())
	}
	window.Store(6)
	_ = get(false) // network response hook, not the one-shot cache
	if state := clock.snapshot(); state.Err != nil || state.FirstSeq != 400 || state.Start != 12*time.Second {
		t.Fatalf("native refresh lost the shared source clock: %+v", state)
	}
}
