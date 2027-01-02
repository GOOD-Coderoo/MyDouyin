package media

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLiveHLSTimelineDiagnosticGateReasons(t *testing.T) {
	const source = "http://127.0.0.1/live.m3u8?token=never-save-this"
	plain := liveTimelinePlaylist(400, "", "2", "2")
	for name, tc := range map[string]struct {
		route  *proxyRoute
		source string
		vod    bool
		reason string
	}{
		"nil":         {reason: "no_route"},
		"vod":         {route: &proxyRoute{}, vod: true, reason: "vod"},
		"not hls":     {route: &proxyRoute{}, source: "http://127.0.0.1/live.mp4", reason: "not_hls"},
		"custom":      {route: &proxyRoute{playlist: func(http.ResponseWriter, *http.Request) {}}, reason: "custom_playlist"},
		"flv":         {route: &proxyRoute{flv: &flvPlan{}}, reason: "flv"},
		"dash":        {route: &proxyRoute{dash: &dashPlan{}}, reason: "dash"},
		"sabr":        {route: &proxyRoute{sabr: &sabrPlan{}}, reason: "sabr"},
		"split":       {route: &proxyRoute{split: &hlsSplit{}}, reason: "hls_split"},
		"remux":       {route: &proxyRoute{hevcRemux: &tsFMP4Plan{}}, reason: "remux"},
		"transformed": {route: &proxyRoute{responseTransform: &ResponseTransform{}}, reason: "response_transform"},
		"ad filter":   {route: &proxyRoute{filterAds: true}, reason: "ad_filter"},
		"passthrough": {route: &proxyRoute{passthrough: true}, reason: "passthrough"},
		"extension":   {route: &proxyRoute{cachedBody: []byte(strings.ReplaceAll(plain, "seg.ts", "seg.m4s"))}, reason: "ts_extension"},
	} {
		t.Run(name, func(t *testing.T) {
			u := tc.source
			if u == "" {
				u = source
			}
			clock, diagnostic := tc.route.prepareSubtitleTimelineWithDiagnostics(u, tc.vod)
			if clock != nil || diagnostic.Mode != "legacy" || diagnostic.Reason != tc.reason {
				t.Fatalf("clock=%v diagnostic=%+v, want reason %s", clock, diagnostic, tc.reason)
			}
			if tc.route != nil && tc.route.subtitleTimeline.Load() != nil {
				t.Fatal("observing a gate reason installed an unsupported timeline")
			}
		})
	}
	route := &proxyRoute{}
	route.hasEncryption.Store(true)
	if clock, d := route.prepareSubtitleTimelineWithDiagnostics(source, false); clock != nil || d.Reason != "encrypted" {
		t.Fatalf("encrypted gate: clock=%v diagnostic=%+v", clock, d)
	}
}

func TestLiveHLSTimelineDiagnosticManifestReasonsPreserveGates(t *testing.T) {
	plain := liveTimelinePlaylist(400, "", "2", "2")
	for reason, tag := range map[string]string{
		"manifest_discontinuity": "#EXT-X-DISCONTINUITY",
		"manifest_part":          "#EXT-X-PART:DURATION=0.5,URI=\"private.m4s\"",
		"manifest_start":         "#EXT-X-START:TIME-OFFSET=-4",
		"manifest_skip":          "#EXT-X-SKIP:SKIPPED-SEGMENTS=2",
	} {
		for format, media := range map[string]string{"TS": plain, "fMP4": liveTimelineFMP4Playlist(400, "", liveTimelineFMP4Map, "2", "2")} {
			t.Run(format+"/"+reason, func(t *testing.T) {
				text := strings.Replace(media, "#EXTINF:2,", tag+"\n#EXTINF:2,", 1)
				segments := liveTimelineSegments(t, text)
				if _, err := liveHLSEpoch(text, segments); !errors.Is(err, errLiveHLSChanged) {
					t.Fatalf("original gate error changed: %v", err)
				}
				route := &proxyRoute{cachedBody: []byte(text)}
				clock, d := route.prepareSubtitleTimelineWithDiagnostics("http://127.0.0.1/live.m3u8", false)
				if clock != nil || d.Mode != "legacy" || d.Reason != reason || d.SegmentCount != 2 || d.FirstSeq == nil || *d.FirstSeq != 400 {
					t.Fatalf("manifest reason not preserved: clock=%v diagnostic=%+v", clock, d)
				}
			})
		}
	}
}

func TestLiveHLSTimelineDiagnosticMalformedMapsAreNotTS(t *testing.T) {
	for name, tc := range map[string]struct{ tag, reason string }{
		"missing attributes":   {`#EXT-X-MAP`, "manifest_map"},
		"empty attributes":     {`#EXT-X-MAP:`, "manifest_map"},
		"missing URI":          {`#EXT-X-MAP:BYTERANGE="1024@0"`, "manifest_map"},
		"empty URI":            {`#EXT-X-MAP:URI=""`, "manifest_map"},
		"unquoted URI":         {`#EXT-X-MAP:URI=init.mp4`, "manifest_map"},
		"unclosed URI":         {`#EXT-X-MAP:URI="init.mp4`, "manifest_map"},
		"invalid URI":          {`#EXT-X-MAP:URI="http://[bad"`, "manifest_map"},
		"duplicate URI":        {`#EXT-X-MAP:URI="init.mp4",URI="other.mp4"`, "manifest_map"},
		"invalid range":        {`#EXT-X-MAP:URI="init.mp4",BYTERANGE="invalid"`, "playlist_parse"},
		"negative range":       {`#EXT-X-MAP:URI="init.mp4",BYTERANGE="1024@-1"`, "playlist_parse"},
		"implicit init offset": {`#EXT-X-MAP:URI="init.mp4",BYTERANGE="1024"`, "manifest_map"},
		"unquoted range":       {`#EXT-X-MAP:URI="init.mp4",BYTERANGE=1024@0`, "manifest_map"},
		"empty range":          {`#EXT-X-MAP:URI="init.mp4",BYTERANGE=""`, "manifest_map"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, media := range []string{liveTimelinePlaylist(400, "", "2", "2"), strings.ReplaceAll(liveTimelinePlaylist(400, "", "2", "2"), "seg.ts", "seg.m4s")} {
				text := strings.Replace(media, "#EXTINF:", tc.tag+"\n#EXTINF:", 1)
				route := &proxyRoute{cachedBody: []byte(text)}
				clock, d := route.prepareSubtitleTimelineWithDiagnostics("http://127.0.0.1/live.m3u8", false)
				if clock != nil || route.subtitleTimeline.Load() != nil || d.Mode != "legacy" || d.Reason != tc.reason {
					t.Fatalf("malformed MAP fell back to TS: clock=%v diagnostic=%+v", clock, d)
				}
				native := newLiveHLSTimeline()
				native.observe(text, "http://127.0.0.1/live.m3u8")
				if state := native.snapshot(); state.Ready || state.Err == nil || native.diagnostics().Reason != tc.reason {
					t.Fatalf("malformed native MAP established an origin: %+v %+v", state, native.diagnostics())
				}
			}
		})
	}
}

func TestLiveHLSTimelineDiagnosticFMP4EncryptionCannotBeHiddenByKeyNone(t *testing.T) {
	text := liveTimelineFMP4Playlist(400, "", liveTimelineFMP4Map+"\n#EXT-X-KEY:METHOD=NONE", "2", "2")
	text = strings.Replace(text, liveTimelineFMP4Map, "#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n"+liveTimelineFMP4Map, 1)
	segments := liveTimelineSegments(t, text)
	if segments[0].key != "" {
		t.Fatal("fixture did not isolate encrypted initialization metadata")
	}
	if _, reason, err := liveHLSEpochDiagnostic(text, segments); !errors.Is(err, errLiveHLSFormat) || reason != "encrypted" {
		t.Fatalf("encrypted initialization metadata accepted: reason=%s err=%v", reason, err)
	}
	route := &proxyRoute{cachedBody: []byte(text)}
	if clock, d := route.prepareSubtitleTimelineWithDiagnostics("http://127.0.0.1/live.m3u8", false); clock != nil || d.Reason != "encrypted" {
		t.Fatalf("encrypted init installed shared clock: clock=%v diagnostic=%+v", clock, d)
	}
}

func TestLiveHLSTimelineDiagnosticRejectsMalformedMapBeforeSegmentsExist(t *testing.T) {
	route := &proxyRoute{cachedBody: []byte("#EXTM3U\n#EXT-X-MAP:URI=\"\"\n")}
	if clock, d := route.prepareSubtitleTimelineWithDiagnostics("http://127.0.0.1/live.m3u8", false); clock != nil || d.Mode != "legacy" || d.Reason != "manifest_map" {
		t.Fatalf("empty malformed MAP installed a pending clock: clock=%v diagnostic=%+v", clock, d)
	}
}

func TestLiveHLSTimelineDiagnosticReportsStateWithoutSourceData(t *testing.T) {
	plain := liveTimelinePlaylist(400, "", "2", "2")
	route := &proxyRoute{cachedBody: []byte(plain)}
	clock, initial := route.prepareSubtitleTimelineWithDiagnostics("http://127.0.0.1/live.m3u8?private=secret", false)
	if clock == nil || initial.Mode != "shared_pending" || initial.Reason != "native_origin_pending" || initial.FirstSeq != nil {
		t.Fatalf("preflight was mistaken for actual native origin: %+v", initial)
	}
	audio := &SubtitleAudio{hls: &subtitleHLS{live: true, playbackTimeline: clock}, clockDiagnostic: initial}
	clock.observe(plain, "http://127.0.0.1/live.m3u8?private=secret")
	ready := audio.PlaybackTimelineDiagnostics()
	if !audio.PlaybackTimeline() || ready.Mode != "shared_ready" || ready.Reason != "" || ready.SegmentCount != 2 || ready.FirstSeq == nil || *ready.FirstSeq != 400 {
		t.Fatalf("native ready state not visible: %+v", ready)
	}
	*ready.FirstSeq = 999
	if *audio.PlaybackTimelineDiagnostics().FirstSeq != 400 {
		t.Fatal("diagnostic consumer mutated the native origin")
	}
	late := liveTimelinePlaylist(900, "", "2", "2")
	if _, err := clock.align(liveTimelineSegments(t, late), late); !errors.Is(err, errLiveHLSTimeline) {
		t.Fatalf("original no-overlap rejection changed: %v", err)
	}
	rejected := audio.PlaybackTimelineDiagnostics()
	if rejected.Mode != "rejected" || rejected.Reason != "no_overlap" || *rejected.FirstSeq != 400 {
		t.Fatalf("alignment rejection not observable: %+v", rejected)
	}
	data, err := json.Marshal(rejected)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for key := range fields {
		if key != "mode" && key != "reason" && key != "segment_count" && key != "first_seq" {
			t.Fatalf("unexpected potentially sensitive diagnostic field %q", key)
		}
	}
	for _, secret := range []string{"http", "private", "secret", "token", "seg.ts", "identity", "header", "transcript"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("clock diagnostic leaked source data: %s", data)
		}
	}
}

type diagnosticSubtitleSource struct{ input subtitleLocation }

func (s diagnosticSubtitleSource) subtitleSource() subtitleLocation { return s.input }

func TestSubtitlePlaybackTimelineDiagnosticPreservesActualSourceReason(t *testing.T) {
	text := strings.Replace(liveTimelinePlaylist(400, "", "2", "2"), "#EXTINF:2,", "#EXT-X-DISCONTINUITY\n#EXTINF:2,", 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte(text))
	}))
	t.Cleanup(server.Close)
	source, release, err := localProxy.registerOptions(t.Context(), server.URL+"/live.m3u8", StreamOptions{}, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	clock, diagnostic := localProxy.routeOf(source).prepareSubtitleTimelineWithDiagnostics(source, false)
	if diagnostic.Reason != "manifest_discontinuity" {
		t.Fatalf("unexpected route gate: %+v", diagnostic)
	}
	provider := diagnosticSubtitleSource{input: subtitleLocation{url: source, timeline: clock, clockDiagnostic: diagnostic}}
	reader, err := OpenSubtitleAudio(t.Context(), provider, "https://different.invalid/not-the-playback.mp4", StreamOptions{}, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	got := reader.PlaybackTimelineDiagnostics()
	if reader.PlaybackTimeline() || got.Mode != "legacy" || got.Reason != "manifest_discontinuity" {
		t.Fatalf("source reason lost or guessed from the fallback address: %+v", got)
	}
	*got.FirstSeq = 999
	if *reader.PlaybackTimelineDiagnostics().FirstSeq != 400 {
		t.Fatal("diagnostic consumer mutated the recorded source reason")
	}
}
