//go:build (darwin && !ios) || windows || (linux && !android)

package media

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func subtitleSafetyPlaylist(first int, fmp4 bool) string {
	text := fmt.Sprintf("#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:%d\n", first)
	ext := "ts"
	if fmp4 {
		text += "#EXT-X-MAP:URI=\"init.mp4\"\n"
		ext = "m4s"
	}
	for seq := first; seq < first+3; seq++ {
		text += fmt.Sprintf("#EXTINF:1,\nseg_%d.%s\n", seq, ext)
	}
	return text
}

func subtitleSafetyPCM(start, duration time.Duration) SubtitlePCM {
	pcm := newSubtitlePCM(start, duration)
	for range cap(pcm.Samples) {
		pcm.Samples = append(pcm.Samples, 7000)
	}
	pcm.End = pcm.Start + time.Duration(len(pcm.Samples))*pcmTick
	return pcm
}

func TestSubtitlePlaybackTimelineExpiredHistoryDoesNotPadSilence(t *testing.T) {
	for _, fmp4 := range []bool{false, true} {
		t.Run(fmt.Sprintf("map_%v", fmp4), func(t *testing.T) {
			var mediaGets atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/stream.m3u8" {
					mediaGets.Add(1)
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, subtitleSafetyPlaylist(130, fmp4))
			}))
			defer server.Close()
			source := server.URL + "/stream.m3u8"
			clock := newLiveHLSTimeline()
			for first := 1; first <= 130; first++ {
				clock.observe(subtitleSafetyPlaylist(first, fmp4), source)
			}
			oldest := clock.entries[13].segment
			if state := clock.snapshot(); !state.Ready || state.Err != nil || oldest.start != 12*time.Second || len(clock.entries) != liveHLSTimelineKeep {
				t.Fatalf("fixture did not retain an unbroken bounded clock: %+v oldest=%+v count=%d", state, oldest, len(clock.entries))
			}
			h := &subtitleHLS{root: source, live: true, playbackTimeline: clock, last: oldest, decoded: subtitleSafetyPCM(oldest.start, oldest.dur)}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			// The shared assembler must reject unproven history before the
			// outer reader deliberately switches to the uncalibrated contract.
			got, err := h.readOnce(ctx, 0, 500*time.Millisecond)
			if !errors.Is(err, errLiveHLSHistory) || len(got.Samples) != 0 || mediaGets.Load() != 0 {
				t.Fatalf("expired read fabricated silence or fetched newer media: samples=%d gets=%d err=%v", len(got.Samples), mediaGets.Load(), err)
			}
			if d := clock.diagnostics(); d.Mode != "rejected" || d.Reason != "history_expired" || clock.snapshot().Err != nil || clock.snapshot().FirstSeq != 1 {
				t.Fatalf("history rejection lost its reason or poisoned the native anchor: %+v state=%+v", d, clock.snapshot())
			}
			// A user seek into retained history is still on the same clock. Its
			// proven cached PCM must not be confused with missing old metadata.
			got, err = h.readOnce(ctx, oldest.start, 500*time.Millisecond)
			if err != nil || len(got.Samples) != 8000 || got.Samples[0] != 7000 || clock.diagnostics().Mode != "shared_ready" || clock.snapshot().FirstSeq != 1 {
				t.Fatalf("valid seek could not recover the stable anchor: [%s,%s) samples=%d err=%v state=%+v", got.Start, got.End, len(got.Samples), err, clock.snapshot())
			}
		})
	}
}

func TestSubtitlePlaybackTimelineHistoryPermitsActualFMP4AudioSpan(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream.m3u8" {
			t.Error("proven cached PCM unexpectedly fetched media")
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, subtitleSafetyPlaylist(130, true))
	}))
	defer server.Close()
	source := server.URL + "/stream.m3u8"
	clock := newLiveHLSTimeline()
	for first := 1; first <= 130; first++ {
		clock.observe(subtitleSafetyPlaylist(first, true), source)
	}
	oldest := clock.entries[13].segment
	for _, tc := range []struct {
		name       string
		at, offset time.Duration
		zeros      int
		wantErr    bool
	}{
		{"negative_audio_preroll", 11950 * time.Millisecond, -80 * time.Millisecond, 0, false},
		{"discarded_predecessor_could_cover_gap", 12050 * time.Millisecond, 80 * time.Millisecond, 0, true},
		{"missing_history_before_preroll", 11800 * time.Millisecond, -80 * time.Millisecond, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &subtitleHLS{root: source, live: true, playbackTimeline: clock, last: oldest, decoded: subtitleSafetyPCM(oldest.start+tc.offset, oldest.dur)}
			got, err := h.readOnce(t.Context(), tc.at, 200*time.Millisecond)
			if tc.wantErr {
				if !errors.Is(err, errLiveHLSHistory) || len(got.Samples) != 0 {
					t.Fatalf("unproven gap became silence: samples=%d err=%v", len(got.Samples), err)
				}
				return
			}
			if err != nil || got.Start != tc.at || got.End != tc.at+200*time.Millisecond {
				t.Fatalf("valid audio span rejected: [%s,%s) err=%v", got.Start, got.End, err)
			}
			for i, sample := range got.Samples {
				want := int16(7000)
				if i < tc.zeros {
					want = 0
				}
				if sample != want {
					t.Fatalf("real audio/gap changed at sample %d: got %d want %d", i, sample, want)
				}
			}
		})
	}
	// A positive audio offset at the first native epoch really is an initial
	// gap; there is no earlier published fragment whose unavailable tail could
	// cover it. Preserve that gap rather than rejecting all source offsets.
	initial := newLiveHLSTimeline()
	initial.ready, initial.firstSeq = true, oldest.seq
	h := &subtitleHLS{live: true, vod: []subtitleSegment{oldest}, playbackTimeline: initial, last: oldest, decoded: subtitleSafetyPCM(oldest.start+80*time.Millisecond, oldest.dur)}
	got, err := h.read(t.Context(), oldest.start, 200*time.Millisecond)
	if err != nil || len(got.Samples) != 3200 {
		t.Fatalf("first epoch source offset rejected: samples=%d err=%v", len(got.Samples), err)
	}
	for i, sample := range got.Samples {
		want := int16(7000)
		if i < 1280 {
			want = 0
		}
		if sample != want {
			t.Fatalf("first epoch gap changed at sample %d: got %d want %d", i, sample, want)
		}
	}
}

func TestLiveHLSTimelineHistoryUsesSelectedMetadataSnapshot(t *testing.T) {
	const source = "http://127.0.0.1/stream.m3u8"
	clock := newLiveHLSTimeline()
	text := subtitleSafetyPlaylist(1, true)
	clock.observe(text, source)
	fresh, _, err := parseSubtitlePlaylist(source, text)
	if err != nil {
		t.Fatal(err)
	}
	if ready, err := clock.align(fresh, text); !ready || err != nil {
		t.Fatalf("initial alignment: ready=%v err=%v", ready, err)
	}
	_, history := clock.readSegments(0, fresh)
	for first := 2; first <= 130; first++ {
		clock.observe(subtitleSafetyPlaylist(first, true), source)
	}
	if err := clock.checkReadHistory(0, history, 0); err != nil {
		t.Fatalf("retention evicted a reader's already proven metadata: %v", err)
	}
	if clock.snapshot().FirstSeq != 1 || clock.snapshot().Err != nil {
		t.Fatal("native window refresh rebuilt the clock anchor")
	}
	pending := newLiveHLSTimeline()
	if err := pending.checkReadHistory(0, history, 0); err != nil {
		t.Fatalf("pending clock was mistaken for expired history: %v", err)
	}
}

func TestSubtitlePlaybackTimelineOrdinaryInflightResetDropsPCM(t *testing.T) {
	// Rejection occurs inside the segment GET, after the reader aligned its
	// playlist. No decoder replacement is needed: fail-closed must stop before
	// these media bytes reach a decoder or become a successful partial Read.
	ts := readSubtitleFixture(t, "../../testdata/ts/avc_aac.ts")
	for _, fmp4 := range []bool{false, true} {
		t.Run(fmt.Sprintf("map_%v", fmp4), func(t *testing.T) {
			playlist := subtitleSafetyPlaylist(400, fmp4)
			clock := newLiveHLSTimeline()
			var source string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/stream.m3u8" {
					fmt.Fprint(w, playlist)
					return
				}
				clock.observe(playlist+"#EXT-X-DISCONTINUITY\n", source)
				_, _ = w.Write(ts)
			}))
			defer server.Close()
			source = server.URL + "/stream.m3u8"
			clock.observe(playlist, source)
			h := &subtitleHLS{root: source, live: true, playbackTimeline: clock}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			// The outer Read may recover by rereading with the legacy clock;
			// this phase may never release the old shared PCM itself.
			got, err := h.readOnce(ctx, 0, 500*time.Millisecond)
			if !errors.Is(err, errLiveHLSChanged) || len(got.Samples) != 0 || len(h.decoded.Samples) != 0 || clock.snapshot().Err == nil {
				t.Fatalf("rejected ordinary HLS published in-flight PCM: samples=%d cached=%d err=%v state=%+v", len(got.Samples), len(h.decoded.Samples), err, clock.snapshot())
			}
		})
	}
}

func TestSubtitlePlaybackTimelineCachedReturnRejectsChangedEpoch(t *testing.T) {
	for _, fmp4 := range []bool{false, true} {
		t.Run(fmt.Sprintf("map_%v", fmp4), func(t *testing.T) {
			seg := subtitleSegment{seq: 400, dur: time.Second}
			if fmp4 {
				seg.init.url = "init.mp4"
			}
			clock := newLiveHLSTimeline()
			clock.ready, clock.firstSeq = true, seg.seq
			h := &subtitleHLS{live: true, vod: []subtitleSegment{seg}, playbackTimeline: clock, last: seg, decoded: subtitleSafetyPCM(0, time.Second)}
			// Hold the clock while this otherwise cache-only Read completes its
			// assembly. The shared-clock validation must synchronize even without
			// another fetch or decode; an already rejected epoch is never PCM.
			clock.mu.Lock()
			type result struct {
				pcm SubtitlePCM
				err error
			}
			done := make(chan result, 1)
			go func() {
				pcm, err := h.readOnce(t.Context(), 0, 500*time.Millisecond)
				done <- result{pcm, err}
			}()
			clock.err, clock.reason = errLiveHLSChanged, "manifest_discontinuity"
			clock.mu.Unlock()
			got := <-done
			if !errors.Is(got.err, errLiveHLSChanged) || len(got.pcm.Samples) != 0 || len(h.decoded.Samples) != 0 {
				t.Fatalf("cache-only return escaped shared clock validation: samples=%d cached=%d err=%v", len(got.pcm.Samples), len(h.decoded.Samples), got.err)
			}
		})
	}
}
