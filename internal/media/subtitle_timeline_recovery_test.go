//go:build (darwin && !ios) || windows || (linux && !android)

package media

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func subtitleRecoveryPlaylist(first int, fmp4, changed, discontinuity bool) string {
	text := fmt.Sprintf("#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:%d\n", first)
	if discontinuity {
		text += "#EXT-X-DISCONTINUITY\n"
	}
	ext := "ts"
	if fmp4 {
		text += "#EXT-X-MAP:URI=\"init.mp4\"\n"
		ext = "m4s"
	}
	token := "old"
	if changed {
		token = "new"
	}
	for seq := first; seq < first+4; seq++ {
		text += fmt.Sprintf("#EXTINF:2,\nsegment-%d.%s?token=%s\n", seq, ext, token)
	}
	return text
}

func TestSubtitlePlaybackTimelineRecoversOrdinaryHLSChanges(t *testing.T) {
	requireSubtitleDecoder(t)
	ts := readSubtitleFixture(t, "../../testdata/ts/avc_aac.ts")
	init, fragments := subtitlePCMFMP4Fixture(t, 0)
	for _, fmp4 := range []bool{false, true} {
		for _, change := range []struct {
			name, reason string
			first        int
			disc, token  bool
		}{
			{name: "discontinuity", reason: "manifest_discontinuity", first: 400, disc: true},
			{name: "same_sequence_signed_url", reason: "segment_identity", first: 400, token: true},
			{name: "stalled_past_retained_window", reason: "history_expired", first: 530},
		} {
			t.Run(fmt.Sprintf("map_%v/%s", fmp4, change.name), func(t *testing.T) {
				var transitioned atomic.Bool
				var mediaGets, initGets atomic.Int32
				playlist := func() string {
					return subtitleRecoveryPlaylist(change.first, fmp4, change.token, change.disc)
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/live.m3u8":
						fmt.Fprint(w, playlist())
					case "/init.mp4":
						initGets.Add(1)
						_, _ = w.Write(init)
					default:
						mediaGets.Add(1)
						if !transitioned.Load() || change.token && r.URL.Query().Get("token") != "new" {
							t.Error("recovery fetched stale epoch media")
						}
						var seq int
						if _, err := fmt.Sscanf(r.URL.Path, "/segment-%d.", &seq); err != nil || seq < change.first || seq >= change.first+4 {
							http.NotFound(w, r)
							return
						}
						if fmp4 {
							_, _ = w.Write(fragments[(seq-400)%len(fragments)])
						} else {
							_, _ = w.Write(ts)
						}
					}
				}))
				defer server.Close()
				source := server.URL + "/live.m3u8"
				clock := newLiveHLSTimeline()
				original := subtitleRecoveryPlaylist(400, fmp4, false, false)
				clock.observe(original, source)
				oldSegments, _, err := parseSubtitlePlaylist(source, original)
				if err != nil {
					t.Fatal(err)
				}
				h := &subtitleHLS{root: source, live: true, playbackTimeline: clock,
					cache:    map[string][]byte{server.URL + "/init.mp4\x00": []byte("stale initialization")},
					timeline: map[int64]time.Duration{400: 0}, last: oldSegments[0], decoded: subtitleSafetyPCM(0, 2*time.Second)}
				a := &SubtitleAudio{hls: h}
				if !a.PlaybackTimeline() {
					t.Fatal("initial playback clock was not shared")
				}
				if change.first > 400 {
					for first := 401; first <= change.first; first++ {
						clock.observe(subtitleRecoveryPlaylist(first, fmp4, false, false), source)
					}
				} else {
					clock.observe(playlist(), source)
				}
				transitioned.Store(true)
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				for _, at := range []time.Duration{0, 2500 * time.Millisecond} {
					pcm, err := h.read(ctx, at, 500*time.Millisecond)
					if err != nil || pcm.Start != at || pcm.End != at+500*time.Millisecond || len(pcm.Samples) != 8000 {
						t.Fatalf("recovery failed at %s: [%s,%s) samples=%d err=%v", at, pcm.Start, pcm.End, len(pcm.Samples), err)
					}
					var nonzero, oldSentinel int
					for _, sample := range pcm.Samples {
						if sample != 0 {
							nonzero++
						}
						if sample == 7000 {
							oldSentinel++
						}
					}
					if nonzero == 0 || oldSentinel == len(pcm.Samples) {
						t.Fatalf("recovery returned fabricated silence or stale shared PCM: nonzero=%d old=%d", nonzero, oldSentinel)
					}
				}
				d := a.PlaybackTimelineDiagnostics()
				if a.PlaybackTimeline() || d.Mode != "legacy" || d.Reason != change.reason || d.FirstSeq != nil {
					t.Fatalf("fallback still claimed a shared timeline: %+v", d)
				}
				if strings.Contains(d.Reason, "http") || strings.Contains(d.Reason, "token") || clock.snapshot().FirstSeq != 400 {
					t.Fatalf("fallback exposed source data or invented a native anchor: %+v state=%+v", d, clock.snapshot())
				}
				if mediaGets.Load() < 2 || fmp4 && initGets.Load() == 0 {
					t.Fatalf("new epoch was not decoded or old init cache survived: media=%d init=%d", mediaGets.Load(), initGets.Load())
				}
			})
		}
	}
}

func TestSubtitlePlaybackTimelineFallbackIsBoundedAndHonorsCancellation(t *testing.T) {
	clock := newLiveHLSTimeline()
	clock.ready, clock.firstSeq = true, 400
	clock.reject(errLiveHLSChanged, "manifest_discontinuity")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h := &subtitleHLS{live: true, playbackTimeline: clock, vod: []subtitleSegment{{seq: 400, dur: time.Second}},
		last: subtitleSegment{seq: 400, dur: time.Second}, decoded: subtitleSafetyPCM(0, time.Second)}
	pcm, err := h.read(ctx, 0, 500*time.Millisecond)
	if !errors.Is(err, context.Canceled) || len(pcm.Samples) != 0 || h.playbackTimed() || len(h.decoded.Samples) != 0 {
		t.Fatalf("cancelled fallback returned old data or kept the stale contract: samples=%d cached=%d shared=%v err=%v", len(pcm.Samples), len(h.decoded.Samples), h.playbackTimed(), err)
	}
	var gets atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	h.root = server.URL + "/live.m3u8"
	_, err = h.read(t.Context(), 0, 500*time.Millisecond)
	if err == nil || gets.Load() != 1 {
		t.Fatalf("fallback hid a network failure or retried without a bound: gets=%d err=%v", gets.Load(), err)
	}
}

func TestSubtitlePlaybackTimelineRecoversInflightResetWithFreshPCM(t *testing.T) {
	requireSubtitleDecoder(t)
	ts := readSubtitleFixture(t, "../../testdata/ts/avc_aac.ts")
	init, fragments := subtitlePCMFMP4Fixture(t, 0)
	for _, fmp4 := range []bool{false, true} {
		t.Run(fmt.Sprintf("map_%v", fmp4), func(t *testing.T) {
			clock := newLiveHLSTimeline()
			var changed atomic.Bool
			var segmentGets atomic.Int32
			var source string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/live.m3u8":
					fmt.Fprint(w, subtitleRecoveryPlaylist(400, fmp4, changed.Load(), changed.Load()))
				case "/init.mp4":
					_, _ = w.Write(init)
				default:
					segmentGets.Add(1)
					if changed.CompareAndSwap(false, true) {
						// The old bytes were fetched after alignment but are no
						// longer admissible shared-clock input. A successful Read
						// must fetch again after making its fallback observable.
						clock.observe(subtitleRecoveryPlaylist(400, fmp4, true, true), source)
					}
					if fmp4 {
						_, _ = w.Write(fragments[0])
					} else {
						_, _ = w.Write(ts)
					}
				}
			}))
			defer server.Close()
			source = server.URL + "/live.m3u8"
			clock.observe(subtitleRecoveryPlaylist(400, fmp4, false, false), source)
			h := &subtitleHLS{root: source, live: true, playbackTimeline: clock, cache: make(map[string][]byte)}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			for _, at := range []time.Duration{0, 2500 * time.Millisecond} {
				pcm, err := h.read(ctx, at, 500*time.Millisecond)
				if err != nil || len(pcm.Samples) != 8000 || pcm.Start != at || pcm.End != at+500*time.Millisecond {
					t.Fatalf("in-flight recovery failed: at=%s samples=%d err=%v", at, len(pcm.Samples), err)
				}
				var energy int64
				for _, sample := range pcm.Samples {
					energy += int64(sample) * int64(sample)
				}
				if energy == 0 {
					t.Fatal("in-flight recovery fabricated silence")
				}
			}
			if h.playbackTimed() || h.playbackDiagnostics().Reason != "manifest_discontinuity" || segmentGets.Load() < 3 || clock.snapshot().FirstSeq != 400 {
				t.Fatalf("read did not retry with a disclosed legacy contract: shared=%v diagnostic=%+v gets=%d state=%+v", h.playbackTimed(), h.playbackDiagnostics(), segmentGets.Load(), clock.snapshot())
			}
		})
	}
}

func TestSubtitleSABRInflightResetFallsBackToItsAudioPlaylist(t *testing.T) {
	requireSubtitleDecoder(t)
	init, fragments := subtitlePCMFMP4Fixture(t, 0)
	const native = "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:400\n#EXTINF:2,\nseg_400.ts\n"
	for _, reason := range []string{"sabr_pts_reset", "sabr_track_reset"} {
		t.Run(reason, func(t *testing.T) {
			plan := &sabrPlan{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/stream.m3u8":
					fmt.Fprint(w, native)
				case "/seg_400.ts":
					// The change is found only after this Read aligned its playlist.
					if reason == "sabr_pts_reset" {
						plan.subtitlePTSChanged.Store(true)
					} else {
						plan.subtitleInitChanged.Store(true)
					}
				case "/audio.m3u8":
					fmt.Fprint(w, subtitleRecoveryPlaylist(400, true, false, false))
				case "/init.mp4":
					_, _ = w.Write(init)
				default:
					_, _ = w.Write(fragments[0])
				}
			}))
			defer server.Close()
			source := server.URL + "/stream.m3u8"
			clock := newLiveHLSTimeline()
			clock.sabr = &sabrSubtitleClock{plan: plan, source: source}
			clock.observe(native, source)
			h := &subtitleHLS{root: source, live: true, playbackTimeline: clock, cache: make(map[string][]byte)}
			pcm, err := h.read(t.Context(), 0, time.Second)
			if err != nil || len(pcm.Samples) != 16000 || !slices.ContainsFunc(pcm.Samples, func(v int16) bool { return v != 0 }) {
				t.Fatalf("subtitles did not go on: samples=%d err=%v", len(pcm.Samples), err)
			}
			if d := h.playbackDiagnostics(); h.playbackTimed() || d.Mode != "legacy" || d.Reason != reason {
				t.Fatalf("fallback still claims the shared clock: %+v", d)
			}
		})
	}
}
