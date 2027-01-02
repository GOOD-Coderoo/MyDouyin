package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

func sabrClockTestPlan(t *testing.T, dvr time.Duration) *sabrPlan {
	t.Helper()
	vInit, aInit, _, _ := makeSynthSABRMedia()
	vMeta, err := ParseInitTrack(vInit)
	if err != nil {
		t.Fatal(err)
	}
	aMeta, err := ParseInitTrack(aInit)
	if err != nil {
		t.Fatal(err)
	}
	v := newSABRTrackState(SABRTrack{Itag: 136, Codecs: "avc1.4D401F"})
	a := newSABRTrackState(SABRTrack{Itag: 140, Codecs: "mp4a.40.2"})
	v.initData, v.meta, a.initData, a.meta = vInit, vMeta, aInit, aMeta
	v.live, a.live = dvr == 0, dvr == 0
	p := &sabrPlan{src: SABRSource{Live: true, DVR: dvr}, useTS: true, video: v, audio: a, progress: make(chan struct{})}
	if dvr > 0 {
		p.window = sabrWindow{headSeq: 1907, headMs: 9535000, maxMs: 9525000, segMs: dvr.Milliseconds()}
	} else {
		for n := 400; n < 408; n++ {
			v.putSegAt(n, []byte{byte(n)}, int64(n-400)*5000, 5000)
			a.putSegAt(n, []byte{byte(n)}, int64(n-400)*5000+80, 5000)
		}
	}
	return p
}

func TestSABRSubtitleTSClockDVRUsesCompleteNativeOrigin(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the shared SABR TS contract is proven for the Windows native player")
	}
	p := sabrClockTestPlan(t, 5*time.Second)
	const source = "http://127.0.0.1:23456/s/clock-test/stream.m3u8"
	route := &proxyRoute{sabr: p}
	clock, diagnostic := route.prepareSubtitleTimelineWithDiagnostics(source, false)
	if clock == nil || diagnostic.Mode != "shared_pending" {
		t.Fatalf("supported SABR TS remained legacy: %+v", diagnostic)
	}
	text := p.livePlaylist(p.video, "", "seg_")
	if strings.Count(text, "#EXTINF:") != 1905 {
		t.Fatal("fixture must contain the full 1905-entry DVR playlist")
	}
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodHead, source, nil),
		httptest.NewRequest(http.MethodGet, source, nil),
	} {
		if request.Method == http.MethodGet {
			request.Header.Set(subtitleAudioHeader, "1")
		}
		route.observeNativeSubtitleTimeline(request, text)
		if clock.snapshot().Ready {
			t.Fatal("HEAD or the subtitle reader established the native origin")
		}
	}
	route.observeNativeSubtitleTimeline(httptest.NewRequest(http.MethodGet, source, nil), text)
	if state := clock.snapshot(); !state.Ready || state.Err != nil || state.FirstSeq != 1 {
		t.Fatalf("complete native playlist origin was lost: %+v", state)
	}
	segments, _, err := parseSubtitlePlaylist(source, text)
	if err != nil {
		t.Fatal(err)
	}
	if ready, err := clock.align(segments, text); !ready || err != nil {
		t.Fatalf("DVR audio did not map to the native origin: ready=%v err=%v", ready, err)
	}
	const at = 9501 * time.Second // seq 1901 + one second, not live-edge-relative zero
	selected := clock.segments(at, segments)
	if len(selected) == 0 || len(selected) > liveHLSTimelineKeep || selected[0].seq != 1901 || selected[0].start != 9500*time.Second {
		t.Fatalf("unbounded or rebased DVR selection: %#v", selected)
	}
	if got := clock.diagnostics().SegmentCount; got > liveHLSTimelineKeep {
		t.Fatalf("DVR clock retained %d entries, limit %d", got, liveHLSTimelineKeep)
	}
	// The producer's window slides; its earliest listed sequence is not a new
	// origin, and a later native request is not a new playback clock.
	p.window.minMs = 100000
	p.window.maxMs += 5000
	p.window.headMs += 5000
	p.window.headSeq++
	refresh := p.livePlaylist(p.video, "", "seg_")
	route.observeNativeSubtitleTimeline(httptest.NewRequest(http.MethodGet, source, nil), refresh)
	fresh, _, _ := parseSubtitlePlaylist(source, refresh)
	if ready, err := clock.align(fresh, refresh); !ready || err != nil {
		t.Fatalf("refresh changed the DVR origin: ready=%v err=%v", ready, err)
	}
	selected = clock.segments(at, fresh)
	if len(selected) == 0 || selected[0].seq != 1901 || selected[0].start != 9500*time.Second || clock.snapshot().FirstSeq != 1 {
		t.Fatal("refresh rebased the immutable native origin")
	}
	// A seek back remains bounded and uses original identities, even when
	// those resources have left the current manifest. Fetching may fail; it
	// must never silently replace them with the new live edge.
	selected = clock.segments(10*time.Second, fresh)
	if len(selected) == 0 || selected[0].seq != 3 || selected[0].start != 10*time.Second || len(selected) > liveHLSTimelineKeep {
		t.Fatal("DVR seek lost the original resource identity")
	}
}

func TestSABRSubtitleTSClockKeepsOrdinaryLimit(t *testing.T) {
	text := sabrOpenPlaylist(1, make([]int64, liveHLSTimelineKeep+1), "", "seg_")
	text = strings.ReplaceAll(text, "#EXTINF:0.000,", "#EXTINF:5.000,")
	segments, _, err := parseSubtitlePlaylist("http://127.0.0.1/plain.m3u8", text)
	if err != nil {
		t.Fatal(err)
	}
	if _, reason, err := liveHLSEpochDiagnostic(text, segments); err == nil || reason != "manifest_limit" {
		t.Fatalf("ordinary HLS limit was relaxed: reason=%s err=%v", reason, err)
	}
}

func TestSABRSubtitleTSClockNativeGETOwnsDVRWindow(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows SABR TS clock")
	}
	p := sabrClockTestPlan(t, 5*time.Second)
	const source = "http://127.0.0.1:23456/s/clock-test/stream.m3u8"
	route := &proxyRoute{sabr: p}
	clock, _ := route.prepareSubtitleTimelineWithDiagnostics(source, false)
	if clock == nil {
		t.Fatal("supported SABR plan did not prepare a shared clock")
	}
	request := func(method, leaf string, subtitle bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, source[:strings.LastIndexByte(source, '/')+1]+leaf, nil)
		if subtitle {
			r.Header.Set(subtitleAudioHeader, "1")
		}
		w := httptest.NewRecorder()
		p.serveObserved(r.Context(), w, r, leaf, route.observeNativeSubtitleTimeline)
		return w
	}
	for _, tc := range []struct {
		method, leaf string
		subtitle     bool
	}{
		{http.MethodHead, "stream.m3u8", false},
		{http.MethodGet, "stream.m3u8", true},
		{http.MethodGet, "audio.m3u8", true},
	} {
		if w := request(tc.method, tc.leaf, tc.subtitle); w.Code != http.StatusOK {
			t.Fatalf("non-native playlist request failed: %d", w.Code)
		}
		if clock.snapshot().Ready || p.dvrOrigin != 0 {
			t.Fatal("HEAD or a subtitle playlist claimed the native/window origin")
		}
		if start, end := p.dvrWindow(); start != 0 || end != 0 {
			t.Fatalf("DVR window exists before native playback: %v..%v", start, end)
		}
	}
	if w := request(http.MethodGet, "stream.m3u8", false); w.Code != http.StatusOK {
		t.Fatal("native GET failed")
	}
	if clock.snapshot().FirstSeq != 1 || p.dvrOrigin != 1 || !clock.snapshot().Ready {
		t.Fatal("native timeline and DVR window chose different origins")
	}
	if start, end := p.dvrWindow(); start != 0 || end != 1902*5*time.Second {
		t.Fatalf("native DVR window = %v..%v", start, end)
	}
}

func TestSABRSubtitleTSClockRejectsUnprovenFormats(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows SABR TS clock")
	}
	for _, tc := range []struct {
		name, reason string
		change       func(*sabrPlan)
	}{
		{"VOD", "sabr", func(p *sabrPlan) { p.src.Live = false }},
		{"separate fMP4", "sabr_non_ts", func(p *sabrPlan) { p.useTS = false }},
		{"muxed fMP4", "sabr_non_ts", func(p *sabrPlan) { p.muxed = true }},
		{"no audio", "sabr_no_audio", func(p *sabrPlan) { p.audio = nil }},
		{"no video init", "sabr_video_init", func(p *sabrPlan) { p.video.initData = nil }},
		{"no audio init", "sabr_audio_init", func(p *sabrPlan) { p.audio.meta = nil }},
		{"AV1", "sabr_video_codec", func(p *sabrPlan) { p.video.meta.Codec = "av1" }},
		{"unknown advertised video", "sabr_video_codec", func(p *sabrPlan) { p.video.track.Codecs = "" }},
		{"Opus", "sabr_audio_codec", func(p *sabrPlan) { p.audio.meta.Codec = "opus" }},
		{"subsecond DVR step", "sabr_dvr_step", func(p *sabrPlan) { p.src.DVR = 500 * time.Millisecond }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := sabrClockTestPlan(t, 5*time.Second)
			tc.change(p)
			route := &proxyRoute{sabr: p}
			clock, diagnostic := route.prepareSubtitleTimelineWithDiagnostics("http://127.0.0.1/s/fixture/stream.m3u8", false)
			if clock != nil || diagnostic.Mode != "legacy" || diagnostic.Reason != tc.reason {
				t.Fatalf("unsupported plan accepted: %+v", diagnostic)
			}
		})
	}
}

func TestSABRSubtitleTSClockRejectsContractChanges(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows SABR TS clock")
	}
	for name, change := range map[string]func(string) string{
		"duration":      func(s string) string { return strings.Replace(s, "#EXTINF:5.000,", "#EXTINF:6.000,", 1) },
		"late resource": func(s string) string { return strings.Replace(s, "seg_1905.ts", "other_1905.ts", 1) },
		"range": func(s string) string {
			return strings.Replace(s, "seg_1905.ts", "#EXT-X-BYTERANGE:10@0\nseg_1905.ts", 1)
		},
		"discontinuity": func(s string) string { return s + "#EXT-X-DISCONTINUITY\n" },
		"partial":       func(s string) string { return s + "#EXT-X-PART:DURATION=0.5,URI=\"part.ts\"\n" },
		"complete":      func(s string) string { return s + "#EXT-X-ENDLIST\n" },
		"identity origin": func(s string) string {
			return strings.Replace(s, "#EXT-X-MEDIA-SEQUENCE:1", "#EXT-X-MEDIA-SEQUENCE:0", 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := sabrClockTestPlan(t, 5*time.Second)
			const source = "http://127.0.0.1:23456/s/clock-test/stream.m3u8"
			route := &proxyRoute{sabr: p}
			clock, _ := route.prepareSubtitleTimelineWithDiagnostics(source, false)
			text := p.livePlaylist(p.video, "", "seg_")
			route.observeNativeSubtitleTimeline(httptest.NewRequest(http.MethodGet, source, nil), text)
			changed := change(text)
			segments, _, err := parseSubtitlePlaylist(source, changed)
			if err != nil {
				t.Fatal(err)
			}
			if ready, err := clock.align(segments, changed); ready || err == nil || clock.diagnostics().Reason == "" {
				t.Fatalf("changed producer contract accepted: ready=%v err=%v diagnostics=%+v", ready, err, clock.diagnostics())
			}
		})
	}
	// A different embedded init under unchanged route/seq URLs cannot be
	// smuggled into the shared clock as a seamless track epoch.
	p := sabrClockTestPlan(t, 5*time.Second)
	const source = "http://127.0.0.1:23456/s/clock-test/stream.m3u8"
	route := &proxyRoute{sabr: p}
	clock, _ := route.prepareSubtitleTimelineWithDiagnostics(source, false)
	text := p.livePlaylist(p.video, "", "seg_")
	route.observeNativeSubtitleTimeline(httptest.NewRequest(http.MethodGet, source, nil), text)
	p.storeSegment(sabrSegment{header: sabrMediaHeader{itag: p.audio.track.Itag, isInit: true}, data: append(bytes.Clone(p.audio.initData), 0)}, &sabrParsedResponse{})
	segments, _, _ := parseSubtitlePlaylist(source, text)
	if ready, err := clock.align(segments, text); ready || !errors.Is(err, errLiveHLSChanged) || clock.diagnostics().Reason != "sabr_track_reset" {
		t.Fatalf("track init reset accepted: ready=%v err=%v diagnostics=%+v", ready, err, clock.diagnostics())
	}
	// Live YouTube segments may carry an embedded init instead of a separate
	// init message. Check that path independently, including a valid replacement
	// init whose track timescale changed while the segment URL stayed stable.
	p = sabrClockTestPlan(t, 5*time.Second)
	p.video.initData = makeSynthVideoInit(16000, 0)
	route = &proxyRoute{sabr: p}
	clock, _ = route.prepareSubtitleTimelineWithDiagnostics(source, false)
	text = p.livePlaylist(p.video, "", "seg_")
	route.observeNativeSubtitleTimeline(httptest.NewRequest(http.MethodGet, source, nil), text)
	_, _, videoFragments, _ := makeSynthSABRMedia()
	replacement := append(makeSynthVideoInit(90000, 0), videoFragments[0]...)
	p.storeSegment(sabrSegment{header: sabrMediaHeader{itag: p.video.track.Itag, segNum: 1900, startMs: 9500000, durMs: 5000}, data: replacement}, &sabrParsedResponse{})
	segments, _, _ = parseSubtitlePlaylist(source, text)
	if ready, err := clock.align(segments, text); ready || !errors.Is(err, errLiveHLSChanged) || clock.diagnostics().Reason != "sabr_track_reset" {
		t.Fatalf("embedded track init reset accepted: ready=%v err=%v diagnostics=%+v", ready, err, clock.diagnostics())
	}
}

func TestSABRSubtitleTSClockReadsNativeResourcesAndCancelsPending(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows SABR TS clock")
	}
	vInit, aInit := makeSynthVideoInit(16000, 0), makeSynthAudioInit(48000, 0)
	_, _, video, audio := makeSynthSABRMedia()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var parts []umpPart
		for i := range 3 {
			parts = append(parts, buildSABRMediaParts(byte(10+i), "clock-live", 136, false, 400+i, 120000+int64(i)*1000, 1000, append(bytes.Clone(vInit), video[i]...))...)
			parts = append(parts, buildSABRMediaParts(byte(20+i), "clock-live", 140, false, 400+i, 120080+int64(i)*1000, 1000, append(bytes.Clone(aInit), audio[i]...))...)
		}
		w.Header().Set("Content-Type", "application/vnd.yt-ump")
		_, _ = w.Write(writeUMPParts(parts))
	}))
	defer upstream.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source, release, err := localProxy.registerOptions(ctx, "", StreamOptions{Client: upstream.Client(), SABR: &SABRSource{
		VideoID: "clock-live", StreamingURL: upstream.URL, UstreamerConfig: []byte("synthetic"), Live: true, ForceMPEGTS: true,
		Video: SABRTrack{Itag: 136, Codecs: "avc1.4D401F"}, Audio: &SABRTrack{Itag: 140, Codecs: "mp4a.40.2"},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	route := localProxy.routeOf(source)
	clock, diagnostic := route.prepareSubtitleTimelineWithDiagnostics(source, false)
	if clock == nil {
		t.Fatalf("clock gate: %+v", diagnostic)
	}
	active := diagnosticSubtitleSource{input: subtitleLocation{url: source, timeline: clock, clockDiagnostic: diagnostic}}
	reader, err := OpenSubtitleAudio(ctx, active, "", StreamOptions{}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if !reader.PlaybackTimeline() || reader.hls.media != "" || reader.hls.root != source {
		t.Fatal("shared SABR reader selected independent audio.m3u8")
	}
	readCtx, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if _, err := reader.Read(readCtx, 0, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pending native origin ignored cancellation: %v", err)
	}
	if clock.snapshot().Ready {
		t.Fatal("a pending subtitle read chose the native origin")
	}
	response, err := http.Get(source)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || !clock.snapshot().Ready || clock.snapshot().FirstSeq != 400 {
		t.Fatalf("dedicated SABR serve bypassed the native observation: state=%+v code=%d", clock.snapshot(), response.StatusCode)
	}
	segments, _, err := reader.hls.playlist(ctx, 0)
	if err != nil || len(segments) != 3 || !strings.HasSuffix(segments[0].url, "/seg_400.ts") || segments[0].init.url != "" {
		t.Fatalf("shared reader did not select native TS resources: segments=%+v err=%v", segments, err)
	}
	legacy, err := OpenSubtitleAudio(ctx, nil, source, StreamOptions{}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if legacy.PlaybackTimeline() || !strings.HasSuffix(legacy.hls.media, "/audio.m3u8") {
		t.Fatal("legacy/non-shared SABR audio behavior changed")
	}
}

func TestSABRSubtitleTSClockSourcePhaseIsNotPlaybackOrigin(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows SABR TS clock")
	}
	for _, dvr := range []time.Duration{0, 5 * time.Second} {
		t.Run(dvr.String(), func(t *testing.T) {
			p := sabrClockTestPlan(t, dvr)
			const source = "http://127.0.0.1:23456/s/clock-test/stream.m3u8"
			route := &proxyRoute{sabr: p}
			clock, _ := route.prepareSubtitleTimelineWithDiagnostics(source, false)
			if clock == nil {
				t.Fatal("fixture was rejected")
			}
			// Raw fMP4 time spans the 33-bit *TS output* wrap. Its own
			// timestamps stay continuous; arbitrary request order is harmless.
			p.video.meta.MediaTimeOffset = 320
			p.video.meta.EditDelayTicks = 160
			const scale = int64(16000)
			const sourceEpoch = int64(95442)
			for _, seq := range []int{405, 402, 407, 400, 403} {
				start := int64(seq-400) * 5000
				p.video.putSegAt(seq, []byte{1}, start, 5000)
				rawSeconds := sourceEpoch + int64(seq-400)*5
				p.observeSubtitleVideoPTS(seq, []fMP4Sample{{PTS: rawSeconds * scale}})
			}
			if p.subtitleClockFailure() != "" || clock.snapshot().Ready {
				t.Fatalf("prefetch/replay or natural TS wrap chose/rejected an origin: failure=%s state=%+v", p.subtitleClockFailure(), clock.snapshot())
			}
			text := p.livePlaylist(p.video, "", "seg_")
			route.observeNativeSubtitleTimeline(httptest.NewRequest(http.MethodGet, source, nil), text)
			if !clock.snapshot().Ready || clock.snapshot().Err != nil {
				t.Fatalf("valid phase rejected after native manifest: %+v", clock.snapshot())
			}
			// Identical init, increasing sequence, but source tfdt jumps back.
			p.video.putSegAt(408, []byte{1}, 40000, 5000)
			p.observeSubtitleVideoPTS(408, []fMP4Sample{{PTS: 0}})
			if got := clock.diagnostics(); got.Mode != "rejected" || got.Reason != "sabr_pts_reset" || !errors.Is(clock.snapshot().Err, errLiveHLSChanged) {
				t.Fatalf("same-init source timestamp reset stayed calibrated: %+v state=%+v", got, clock.snapshot())
			}
			segments, _, _ := parseSubtitlePlaylist(source, text)
			if ready, err := clock.align(segments, text); ready || !errors.Is(err, errLiveHLSChanged) {
				t.Fatalf("reset still outputs calibrated data: ready=%v err=%v", ready, err)
			}
		})
	}
}

func TestSABRSubtitleTSClockMissingHeaderTimingFailsClosed(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows SABR TS clock")
	}
	p := sabrClockTestPlan(t, 0)
	route := &proxyRoute{sabr: p}
	clock, _ := route.prepareSubtitleTimelineWithDiagnostics("http://127.0.0.1/s/fixture/stream.m3u8", false)
	p.video.mu.Lock()
	delete(p.video.segTime, 401)
	p.video.mu.Unlock()
	p.observeSubtitleVideoPTS(401, []fMP4Sample{{PTS: 5 * 16000}})
	if got := clock.diagnostics(); got.Mode != "rejected" || got.Reason != "sabr_pts_reset" {
		t.Fatalf("missing producer timing silently accepted: %+v", got)
	}
}
