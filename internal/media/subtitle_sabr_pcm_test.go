//go:build windows

package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Use real repository AAC access units and the production TS muxer. No encoder,
// external network, replacement native player or inferred wall clock is used.
func subtitleSABRTSFixture(t *testing.T, delay time.Duration, wrap bool) [][]byte {
	t.Helper()
	fixture := readSubtitleFixture(t, "../../testdata/ts/avc_aac.ts")
	res, err := demuxTSMode(fixture, false, true)
	if err != nil || res.aacCfg == nil || len(res.audioSamps) == 0 {
		t.Fatalf("fixture AAC: %v", err)
	}
	cfg := res.aacCfg
	audio := &InitTrackMeta{
		TrackID: 2, Timescale: cfg.sampleRate, Codec: "aac", SampleRate: cfg.sampleRate,
		AudioObjectType: cfg.audioObjectType, SampleRateIndex: cfg.freqIdx, ChannelConfig: cfg.asc[1] >> 3 & 15,
	}
	video := &InitTrackMeta{TrackID: 1, Timescale: hevcTimescale, Codec: "avc", NALLengthSize: 4}
	epoch := int64(120) * hevcTimescale
	if wrap {
		// The generated PES timestamps cross 33 bits inside the first segment.
		// subtitleTSAudio must remain the authority for unwrapping them.
		epoch = ts33BitMod - tsBasePTS90k - hevcTimescale
	}
	base := (epoch*int64(cfg.sampleRate) + hevcTimescale/2) / hevcTimescale
	base += int64(delay) * int64(cfg.sampleRate) / int64(time.Second)
	fragments := make([][]byte, 5)
	var frame int64
	for i := range fragments {
		var samples []fMP4Sample
		for frame*aacFrameSamples < int64((i+1)*5)*int64(cfg.sampleRate) {
			at := base + frame*aacFrameSamples
			samples = append(samples, fMP4Sample{DTS: at, PTS: at, Dur: aacFrameSamples, Data: res.audioSamps[frame%int64(len(res.audioSamps))].data})
			frame++
		}
		at := epoch + int64(i*5)*hevcTimescale
		// Only the video PES timestamp is consumed by this audio-only test;
		// the separate native proof owns real rendered-picture validation.
		picture := []fMP4Sample{{DTS: at, PTS: at, Dur: 5 * hevcTimescale, IsSync: true, Data: []byte{0, 0, 0, 2, 0x65, 0x88}}}
		fragments[i], err = muxDASHSegmentToTS(video, picture, audio, samples)
		if err != nil {
			t.Fatal(err)
		}
	}
	return fragments
}

func subtitleSABRTSReference(t *testing.T, fragment []byte, start time.Duration) SubtitlePCM {
	t.Helper()
	data, offset, err := subtitleTSAudio(fragment)
	if err != nil {
		t.Fatal(err)
	}
	file := t.TempDir() + "/audio.mp4"
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	var out SubtitlePCM
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err = decodeSubtitlePCM(ctx, file, 0, func(at time.Duration, samples []int16) bool {
		if len(samples) == 0 {
			return true
		}
		if out.Samples == nil {
			out = newSubtitlePCM(start+offset+at, 7*time.Second)
		}
		out.appendAt(start+offset+at, samples)
		return true
	})
	if err != nil || len(out.Samples) == 0 {
		t.Fatalf("native source reference: %v, samples=%d", err, len(out.Samples))
	}
	return out
}

func TestSubtitleSABRTSPCMRealSpan(t *testing.T) {
	for _, wrap := range []bool{false, true} {
		for _, delay := range []time.Duration{0, 80 * time.Millisecond, -80 * time.Millisecond} {
			t.Run(fmt.Sprintf("wrap_%v_delay_%s", wrap, delay), func(t *testing.T) {
				fragment := subtitleSABRTSFixture(t, delay, wrap)[0]
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(fragment) }))
				defer server.Close()
				seg := subtitleSegment{subtitleResource: subtitleResource{url: server.URL + "/seg_402.ts"}, seq: 402, dur: 5 * time.Second}
				clock := newLiveHLSTimeline()
				clock.sabr = &sabrSubtitleClock{plan: &sabrPlan{}, source: server.URL + "/stream.m3u8"}
				h := &subtitleHLS{root: server.URL + "/stream.m3u8", live: true, playbackTimeline: clock}
				want := subtitleSABRTSReference(t, fragment, 0)
				got, err := h.decode(t.Context(), seg)
				if err != nil {
					t.Fatal(err)
				}
				if delay > 0 && want.End <= seg.dur+40*time.Millisecond {
					t.Fatalf("fixture lacks audio spill: [%s,%s)", want.Start, want.End)
				}
				if got.Start != want.Start || got.End != want.End || !slices.Equal(got.Samples, want.Samples) {
					t.Fatalf("shared SABR TS clipped/padded raw PCM: got [%s,%s) n=%d; native [%s,%s) n=%d", got.Start, got.End, len(got.Samples), want.Start, want.End, len(want.Samples))
				}
			})
		}
	}
}

func TestSubtitleSABRTSPCMRetainedBoundarySeek(t *testing.T) {
	for _, dvr := range []bool{false, true} {
		t.Run(fmt.Sprintf("dvr_%v", dvr), func(t *testing.T) {
			fragments := subtitleSABRTSFixture(t, 80*time.Millisecond, false)
			firstSeq, origin, publishedLast := int64(402), time.Duration(0), int64(406)
			if dvr {
				firstSeq, origin, publishedLast = 1899, 9490*time.Second, 1905
			}
			references := make([]SubtitlePCM, len(fragments))
			for i, fragment := range fragments {
				references[i] = subtitleSABRTSReference(t, fragment, origin+time.Duration(i*5)*time.Second)
			}
			playlist := func(from int64) string {
				var b strings.Builder
				fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXT-X-MEDIA-SEQUENCE:%d\n", from)
				for seq := from; seq <= publishedLast; seq++ {
					fmt.Fprintf(&b, "#EXTINF:5,\nseg_%d.ts\n", seq)
				}
				return b.String()
			}
			var freshFirst atomic.Int64
			freshFirst.Store(firstSeq + 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/stream.m3u8" {
					fmt.Fprint(w, playlist(freshFirst.Load()))
					return
				}
				var seq int64
				if _, err := fmt.Sscanf(r.URL.Path, "/seg_%d.ts", &seq); err != nil || seq < firstSeq || seq >= firstSeq+int64(len(fragments)) {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write(fragments[seq-firstSeq])
			}))
			defer server.Close()
			source := server.URL + "/stream.m3u8"
			clock := newLiveHLSTimeline()
			clock.sabr = &sabrSubtitleClock{plan: &sabrPlan{}, source: source}
			nativeFirst := firstSeq
			if dvr {
				clock.sabr.step, nativeFirst = 5*time.Second, 1
			}
			clock.observe(playlist(nativeFirst), source)
			if state := clock.snapshot(); !state.Ready || state.Err != nil || state.FirstSeq != nativeFirst {
				t.Fatalf("SABR fixture failed to establish actual adapter identity: %+v", state)
			}
			h := &subtitleHLS{root: source, live: true, playbackTimeline: clock}
			readOrigin := origin
			if dvr {
				readOrigin += 5 * time.Second // include the preceding published fragment's real tail
			}
			for _, request := range []struct{ at, length time.Duration }{
				{readOrigin, 17 * time.Second},
				{readOrigin + 5*time.Second, 300 * time.Millisecond},
				{readOrigin + 10*time.Second - 30*time.Millisecond, 200 * time.Millisecond},
				{readOrigin + 15*time.Second, 150 * time.Millisecond},
				{readOrigin + 5*time.Second, 300 * time.Millisecond},
			} {
				want := newSubtitlePCM(request.at, request.length)
				for _, pcm := range references {
					want.appendAt(pcm.Start, pcm.Samples)
				}
				got, err := h.read(t.Context(), request.at, request.length)
				if err != nil {
					t.Fatal(err)
				}
				if got.Start != want.Start || got.End != want.End || !slices.Equal(got.Samples, want.Samples) {
					mismatch := -1
					for i := range min(len(got.Samples), len(want.Samples)) {
						if got.Samples[i] != want.Samples[i] {
							mismatch = i
							break
						}
					}
					t.Fatalf("SABR dvr=%v read [%s,%s) lost native tail; first mismatch sample=%d", dvr, request.at, request.at+request.length, mismatch)
				}
			}
		})
	}
}

func TestSubtitleSABRTSPCMOrdinaryTSContractUnchanged(t *testing.T) {
	fragment := subtitleSABRTSFixture(t, 80*time.Millisecond, false)[0]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(fragment) }))
	defer server.Close()
	seg := subtitleSegment{subtitleResource: subtitleResource{url: server.URL + "/seg_402.ts"}, seq: 402, start: 10 * time.Second, dur: 5 * time.Second}
	for _, mode := range []string{"legacy_live", "ordinary_shared_ts", "ordinary_vod", "sabr_not_live"} {
		t.Run(mode, func(t *testing.T) {
			h := &subtitleHLS{root: server.URL + "/stream.m3u8", live: true}
			switch mode {
			case "ordinary_shared_ts":
				h.playbackTimeline = newLiveHLSTimeline()
			case "ordinary_vod":
				h.live = false
			case "sabr_not_live":
				h.live = false
				h.playbackTimeline = newLiveHLSTimeline()
				h.playbackTimeline.sabr = &sabrSubtitleClock{plan: &sabrPlan{}}
			}
			got, err := h.decode(t.Context(), seg)
			if err != nil || h.sharedSABRTS() || got.Start != seg.start || got.End != seg.start+seg.dur || len(got.Samples) != 80000 {
				t.Fatalf("ordinary TS cap changed: mode=%s [%s,%s) n=%d err=%v", mode, got.Start, got.End, len(got.Samples), err)
			}
			for _, v := range got.Samples[:1280] {
				if v != 0 {
					t.Fatal("ordinary TS initial offset behavior changed")
				}
			}
		})
	}
}

func TestSubtitleSABRTSPCMCallbackGapAndBounds(t *testing.T) {
	// No MAP marker: only the explicitly selected private span contract enables
	// this collector. Retain negative callback starts and actual timestamp gaps.
	seg := subtitleSegment{dur: 2 * time.Second, start: 10 * time.Second}
	data := subtitlePCMSpanFile(
		fMP4Sample{DTS: 0, Dur: 24000, Data: []byte{1}},
		fMP4Sample{DTS: 29760, Dur: 24000, Data: []byte{1}},
	)
	block := make([]int16, 8000)
	for i := range block {
		block[i] = 7000
	}
	for _, offset := range []time.Duration{-80 * time.Millisecond, 0, 80 * time.Millisecond} {
		pcm, err := collectSubtitleSegmentPCMSpan(seg, offset, data, true, func(emit func(time.Duration, []int16) bool) error {
			if !emit(-20*time.Millisecond, block) || !emit(600*time.Millisecond, block) {
				t.Fatal("valid negative callback or genuine gap rejected")
			}
			return io.EOF
		})
		if err != nil || pcm.Start != seg.start+offset-20*time.Millisecond || pcm.End != pcm.Start+1120*time.Millisecond {
			t.Fatalf("SABR span timing: offset=%s [%s,%s) err=%v", offset, pcm.Start, pcm.End, err)
		}
		for i, value := range pcm.Samples {
			want := int16(7000)
			if i >= 8000 && i < 9920 {
				want = 0
			}
			if value != want {
				t.Fatalf("genuine gap/preroll changed at sample %d", i)
			}
		}
		if cap(pcm.Samples) > int((seg.dur+subtitleFMP4MaxLead+subtitleFMP4MaxSpill)/pcmTick) {
			t.Fatal("unbounded SABR PCM allocation")
		}
	}
	for _, offset := range []time.Duration{-subtitleFMP4MaxLead - pcmTick, subtitleFMP4MaxLead + pcmTick} {
		called := false
		_, err := collectSubtitleSegmentPCMSpan(seg, offset, data, true, func(func(time.Duration, []int16) bool) error { called = true; return nil })
		if !errors.Is(err, errSubtitleFMP4Span) || called {
			t.Fatalf("SABR metadata bound reached decoder: called=%t err=%v", called, err)
		}
	}
	for _, at := range []time.Duration{-2 * time.Second, 3 * time.Second, time.Duration(1<<63 - 1)} {
		stopped := false
		_, err := collectSubtitleSegmentPCMSpan(seg, 0, data, true, func(emit func(time.Duration, []int16) bool) error {
			stopped = !emit(at, block)
			return nil
		})
		if !errors.Is(err, errSubtitleFMP4Span) || !stopped {
			t.Fatalf("SABR decoder bound silently truncated: stopped=%t err=%v", stopped, err)
		}
	}
}

func TestSubtitleSABRTSPCMRejectsInflightReset(t *testing.T) {
	fragment := subtitleSABRTSFixture(t, 80*time.Millisecond, false)[0]
	for _, reset := range []string{"pts", "init"} {
		t.Run(reset, func(t *testing.T) {
			const playlist = "#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXT-X-MEDIA-SEQUENCE:402\n#EXTINF:5,\nseg_402.ts\n"
			plan := &sabrPlan{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/stream.m3u8" {
					fmt.Fprint(w, playlist)
					return
				}
				// The producer discovers a change only after this Read aligned
				// its manifest. The fetched bytes must not become trusted PCM.
				if reset == "pts" {
					plan.subtitlePTSChanged.Store(true)
				} else {
					plan.subtitleInitChanged.Store(true)
				}
				_, _ = w.Write(fragment)
			}))
			defer server.Close()
			clock := newLiveHLSTimeline()
			clock.sabr = &sabrSubtitleClock{plan: plan, source: server.URL + "/stream.m3u8"}
			clock.observe(playlist, clock.sabr.source)
			h := &subtitleHLS{root: clock.sabr.source, live: true, playbackTimeline: clock}
			pcm, err := h.read(t.Context(), 0, time.Second)
			if !errors.Is(err, errLiveHLSChanged) || len(pcm.Samples) != 0 || len(h.decoded.Samples) != 0 {
				t.Fatalf("in-flight %s reset published PCM: samples=%d cached=%d err=%v", reset, len(pcm.Samples), len(h.decoded.Samples), err)
			}
		})
	}
}

func TestSubtitleSABRTSPCMRejectsNonTSBytesAndPlaylistGap(t *testing.T) {
	for _, kind := range []string{"non_ts", "playlist_gap"} {
		t.Run(kind, func(t *testing.T) {
			const playlist = "#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXT-X-MEDIA-SEQUENCE:402\n#EXTINF:5,\nseg_402.ts\n"
			var fetched atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/stream.m3u8" {
					text := playlist
					if kind == "playlist_gap" {
						text = strings.Replace(text, "seg_402.ts", "#EXT-X-GAP\nseg_402.ts", 1)
					}
					fmt.Fprint(w, text)
					return
				}
				fetched.Add(1)
				fmt.Fprint(w, "not a TS producer response")
			}))
			defer server.Close()
			clock := newLiveHLSTimeline()
			clock.sabr = &sabrSubtitleClock{plan: &sabrPlan{}, source: server.URL + "/stream.m3u8"}
			clock.observe(playlist, clock.sabr.source)
			h := &subtitleHLS{root: clock.sabr.source, live: true, playbackTimeline: clock}
			pcm, err := h.read(t.Context(), 0, time.Second)
			if err == nil || len(pcm.Samples) != 0 || kind == "playlist_gap" && fetched.Load() != 0 {
				t.Fatalf("broken SABR contract became PCM: kind=%s n=%d fetched=%d err=%v", kind, len(pcm.Samples), fetched.Load(), err)
			}
		})
	}
}
