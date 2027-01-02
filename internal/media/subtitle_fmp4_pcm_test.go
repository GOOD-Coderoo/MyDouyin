//go:build (darwin && !ios) || windows || (linux && !android)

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
	"sync/atomic"
	"testing"
	"time"
)

// Repackage the repository's AAC access units locally. No encoder, subprocess,
// external source, playback decoder or wall-clock timing enters these tests.
func subtitlePCMFMP4Fixture(t *testing.T, delay time.Duration) ([]byte, [][]byte) {
	t.Helper()
	ts := readSubtitleFixture(t, "../../testdata/ts/avc_aac.ts")
	audio, err := demuxTSMode(ts, false, true)
	if err != nil || audio.aacCfg == nil || len(audio.audioSamps) == 0 {
		t.Fatalf("fixture AAC: %v", err)
	}
	cfg := audio.aacCfg.fmp4Config()
	init := buildFMP4Init(buildVideoTrak(1, hevcTimescale, "avc1", 160, 90), cfg)
	const count = 4
	fragments := make([][]byte, count)
	var frame int64
	for i := range fragments {
		var samples []fMP4Sample
		for frame*int64(cfg.samplesPerFrame) < int64((i+1)*2)*int64(cfg.sampleRate) {
			at := 120*int64(cfg.sampleRate) + int64(delay)*int64(cfg.sampleRate)/int64(time.Second) + frame*int64(cfg.samplesPerFrame)
			samples = append(samples, fMP4Sample{DTS: at, PTS: at, Dur: cfg.samplesPerFrame, Data: audio.audioSamps[frame%int64(len(audio.audioSamps))].data})
			frame++
		}
		video := int64(120+i*2) * hevcTimescale
		fragments[i] = muxFMP4Fragment(uint32(i+400), []fMP4Sample{{DTS: video, PTS: video, Dur: 2 * hevcTimescale, IsSync: true, Data: []byte{0}}}, samples)
	}
	return init, fragments
}

// Independently collect all native callbacks of the prepared audio-only file.
// In particular, the first callback may precede zero (codec preroll/edit time).
func subtitlePCMReference(t *testing.T, init, fragment []byte, start time.Duration) SubtitlePCM {
	t.Helper()
	data, offset, err := subtitleFragmentAudio(init, fragment)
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
			out = newSubtitlePCM(start+offset+at, 4*time.Second)
		}
		out.appendAt(start+offset+at, samples)
		return true
	})
	if err != nil || len(out.Samples) == 0 {
		t.Fatalf("native reference: %v (%d samples)", err, len(out.Samples))
	}
	return out
}

func TestSubtitleFMP4PCMPreservesNativeSpan(t *testing.T) {
	requireSubtitleDecoder(t)
	init, fragments := subtitlePCMFMP4Fixture(t, 80*time.Millisecond)
	prepared, offset, err := subtitleFragmentAudio(init, fragments[0])
	if err != nil {
		t.Fatal(err)
	}
	seg := subtitleSegment{init: subtitleResource{url: "init.mp4"}, dur: 2 * time.Second}
	want := subtitlePCMReference(t, init, fragments[0], 0)
	got, err := decodeSubtitleSegment(t.Context(), prepared, ".mp4", seg, offset)
	if err != nil {
		t.Fatal(err)
	}
	if want.End <= seg.dur+40*time.Millisecond {
		t.Fatalf("fixture does not exercise audio spill: [%s,%s)", want.Start, want.End)
	}
	if got.Start != want.Start || got.End != want.End || !slices.Equal(got.Samples, want.Samples) {
		t.Fatalf("raw PCM clipped/padded at video boundary: got [%s,%s) %d samples; want native [%s,%s) %d samples", got.Start, got.End, len(got.Samples), want.Start, want.End, len(want.Samples))
	}
}

func TestSubtitleFMP4PCMRetainedBoundarySeek(t *testing.T) {
	requireSubtitleDecoder(t)
	init, fragments := subtitlePCMFMP4Fixture(t, 80*time.Millisecond)
	references := make([]SubtitlePCM, len(fragments))
	for i, fragment := range fragments {
		references[i] = subtitlePCMReference(t, init, fragment, time.Duration(i*2)*time.Second)
	}
	var first atomic.Int32
	playlist := func(from int) string {
		text := fmt.Sprintf("#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXT-X-MAP:URI=\"init.mp4\"\n", 400+from)
		for i := from; i < len(fragments); i++ {
			text += fmt.Sprintf("#EXTINF:2,\nsegment-%d.m4s\n", 400+i)
		}
		return text
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live.m3u8":
			fmt.Fprint(w, playlist(int(first.Load())))
		case "/init.mp4":
			_, _ = w.Write(init)
		default:
			var seq int
			if _, err := fmt.Sscanf(r.URL.Path, "/segment-%d.m4s", &seq); err != nil || seq < 400 || seq >= 400+len(fragments) {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(fragments[seq-400])
		}
	}))
	defer server.Close()
	h := &subtitleHLS{root: server.URL + "/live.m3u8", live: true, cache: make(map[string][]byte), playbackTimeline: newLiveHLSTimeline()}
	h.playbackTimeline.observe(playlist(0), h.root)
	first.Store(2) // Previous boundary metadata is no longer in the upstream window.
	for _, request := range []struct{ at, length time.Duration }{
		{0, 7 * time.Second},
		{2 * time.Second, 300 * time.Millisecond},
		{4*time.Second - 30*time.Millisecond, 200 * time.Millisecond},
		{6 * time.Second, 150 * time.Millisecond},
		{2 * time.Second, 300 * time.Millisecond},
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
			t.Fatalf("read [%s,%s) discarded previous native tail; got [%s,%s), want [%s,%s), first mismatch sample=%d", request.at, request.at+request.length, got.Start, got.End, want.Start, want.End, mismatch)
		}
	}
}

func subtitlePCMSpanFile(samples ...fMP4Sample) []byte {
	cfg := &fmp4AudioConfig{sampleRate: 48000, channels: 1, samplesPerFrame: 1024, asc: []byte{0x11, 0x88}}
	return subtitleAudioFile(buildAudioTrak(2, cfg), cfg.sampleRate, samples)
}

func TestSubtitleFMP4PCMCallbackTiming(t *testing.T) {
	// This first callback deliberately precedes zero. Its timestamp is real
	// media time, not permission to trim preroll at a guessed audioOffset.
	data := subtitlePCMSpanFile(
		fMP4Sample{DTS: 0, Dur: 48000, Data: []byte{1}},
		fMP4Sample{DTS: 48000, Dur: 48000, Data: []byte{1}},
	)
	for _, offset := range []time.Duration{80 * time.Millisecond, -80 * time.Millisecond, 0} {
		t.Run(offset.String(), func(t *testing.T) {
			seg := subtitleSegment{init: subtitleResource{url: "init.mp4"}, start: 10 * time.Second, dur: 2 * time.Second}
			samples := make([]int16, 32000)
			for i := range samples {
				samples[i] = int16(i%30000 + 1)
			}
			got, err := collectSubtitleSegmentPCM(seg, offset, data, func(emit func(time.Duration, []int16) bool) error {
				if !emit(-20*time.Millisecond, nil) || !emit(-20*time.Millisecond, samples[:16000]) || !emit(980*time.Millisecond, samples[16000:]) {
					t.Fatal("valid native callback refused")
				}
				return io.EOF
			})
			if err != nil || got.Start != seg.start+offset-20*time.Millisecond || got.End != got.Start+2*time.Second || !slices.Equal(got.Samples, samples) {
				t.Fatalf("offset=%s raw=[%s,%s) n=%d err=%v", offset, got.Start, got.End, len(got.Samples), err)
			}
			if cap(got.Samples) > int((seg.dur+subtitleFMP4MaxLead+subtitleFMP4MaxSpill)/pcmTick) {
				t.Fatalf("unbounded capacity: %d", cap(got.Samples))
			}
		})
	}
}

func TestSubtitleFMP4PCMMetadataBounds(t *testing.T) {
	valid := subtitlePCMSpanFile(fMP4Sample{DTS: 0, Dur: 48000, Data: []byte{1}})
	for _, tc := range []struct {
		name   string
		length time.Duration
		offset time.Duration
		data   []byte
	}{
		{"zero_duration", 0, 0, valid},
		{"duration_limit", 181 * time.Second, 0, valid},
		{"duration_overflow", time.Duration(1<<63 - 1), 0, valid},
		{"positive_lead", 2 * time.Second, subtitleFMP4MaxLead + pcmTick, valid},
		{"negative_lead", 2 * time.Second, -subtitleFMP4MaxLead - pcmTick, valid},
		{"huge_packet", 2 * time.Second, 0, subtitlePCMSpanFile(fMP4Sample{DTS: 0, Dur: 48000 * 300, Data: []byte{1}})},
		{"huge_dts", 2 * time.Second, 0, subtitlePCMSpanFile(fMP4Sample{DTS: 1 << 60, Dur: 1024, Data: []byte{1}})},
		{"positive_spill", 2 * time.Second, 0, subtitlePCMSpanFile(fMP4Sample{DTS: 3 * 48000, Dur: 1024, Data: []byte{1}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seg := subtitleSegment{init: subtitleResource{url: "init.mp4"}, dur: tc.length}
			called := false
			pcm, err := collectSubtitleSegmentPCM(seg, tc.offset, tc.data, func(func(time.Duration, []int16) bool) error {
				called = true
				return nil
			})
			if !errors.Is(err, errSubtitleFMP4Span) || called || pcm.Samples != nil {
				t.Fatalf("invalid metadata reached decoder/allocation: called=%v samples=%d err=%v", called, len(pcm.Samples), err)
			}
		})
	}
}

func TestSubtitleFMP4PCMDecoderBounds(t *testing.T) {
	data := subtitlePCMSpanFile(
		fMP4Sample{DTS: 0, Dur: 1024, Data: []byte{1}},
		fMP4Sample{DTS: 2*48000 - 1024, Dur: 1024, Data: []byte{1}},
	)
	for _, tc := range []struct {
		name string
		at   time.Duration
		n    int
	}{
		{"negative_callback", -subtitleFMP4MaxLead - pcmTick, 1},
		{"large_timestamp", time.Duration(1<<63 - 1), 1},
		{"small_timestamp", time.Duration(-1 << 63), 1},
		{"large_buffer", 0, 4*16000 + 1},
		{"late_end", 2990 * time.Millisecond, 1600},
		{"declared_span_exceeded", 0, 34000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seg := subtitleSegment{init: subtitleResource{url: "init.mp4"}, dur: 2 * time.Second}
			stopped := false
			got, err := collectSubtitleSegmentPCM(seg, 0, data, func(emit func(time.Duration, []int16) bool) error {
				stopped = !emit(tc.at, make([]int16, tc.n))
				return nil
			})
			if !errors.Is(err, errSubtitleFMP4Span) || !stopped || got.Samples != nil {
				t.Fatalf("oversized native output silently accepted: stopped=%v samples=%d err=%v", stopped, len(got.Samples), err)
			}
		})
	}
}

func TestSubtitleFMP4PCMActualGapAndExplicitGap(t *testing.T) {
	data := subtitlePCMSpanFile(
		fMP4Sample{DTS: 0, Dur: 24000, Data: []byte{1}},
		fMP4Sample{DTS: 29760, Dur: 24000, Data: []byte{1}},
	)
	seg := subtitleSegment{init: subtitleResource{url: "init.mp4"}, dur: 2 * time.Second}
	block := make([]int16, 8000)
	for i := range block {
		block[i] = 7000
	}
	pcm, err := collectSubtitleSegmentPCM(seg, 80*time.Millisecond, data, func(emit func(time.Duration, []int16) bool) error {
		emit(0, block)
		emit(620*time.Millisecond, block)
		return nil
	})
	if err != nil || pcm.Start != 80*time.Millisecond || pcm.End != 1200*time.Millisecond {
		t.Fatalf("actual short audio interval: [%s,%s) err=%v", pcm.Start, pcm.End, err)
	}
	for i, value := range pcm.Samples {
		want := int16(7000)
		if i >= 8000 && i < 9920 {
			want = 0
		}
		if value != want {
			t.Fatalf("actual timestamp gap altered at sample %d: %d want %d", i, value, want)
		}
	}
	// The delayed audio has no prefix in its raw buffer. Read alone supplies
	// the real initial silence; removing the source offset would fail here.
	initial := &subtitleHLS{vod: []subtitleSegment{seg}, last: seg, decoded: pcm}
	head, err := initial.read(t.Context(), 0, 500*time.Millisecond)
	if err != nil || head.Start != 0 || head.End != 500*time.Millisecond {
		t.Fatalf("initial Read interval: [%s,%s) err=%v", head.Start, head.End, err)
	}
	for i, value := range head.Samples {
		want := int16(7000)
		if i < 1280 {
			want = 0
		}
		if value != want {
			t.Fatalf("initial 80ms source delay changed at sample %d", i)
		}
	}
	partial, err := initial.read(t.Context(), 1500*time.Millisecond, time.Second)
	if !errors.Is(err, io.EOF) || partial.Start != 1500*time.Millisecond || partial.End != 2*time.Second || len(partial.Samples) != 8000 {
		t.Fatalf("final genuine audio absence/EOF: [%s,%s) n=%d err=%v", partial.Start, partial.End, len(partial.Samples), err)
	}
	h := &subtitleHLS{
		vod:  []subtitleSegment{seg, {init: seg.init, seq: 1, start: 2 * time.Second, dur: 2 * time.Second, gap: true}},
		last: seg, decoded: pcm,
	}
	gap, err := h.read(t.Context(), 2500*time.Millisecond, time.Second)
	if err != nil || gap.Start != 2500*time.Millisecond || gap.End != 3500*time.Millisecond {
		t.Fatalf("explicit GAP interval: [%s,%s) err=%v", gap.Start, gap.End, err)
	}
	for i, value := range gap.Samples {
		if value != 0 {
			t.Fatalf("explicit GAP fabricated audio at sample %d", i)
		}
	}
}

func TestSubtitleFMP4PCMLookbackIsBounded(t *testing.T) {
	for _, fmp4 := range []bool{true, false} {
		t.Run(fmt.Sprintf("map_%v", fmp4), func(t *testing.T) {
			playlist := func(from int) string {
				text := fmt.Sprintf("#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:%d\n", 400+from)
				ext := "ts"
				if fmp4 {
					ext = "m4s"
					text += "#EXT-X-MAP:URI=\"init.mp4\"\n"
				}
				for i := from; i < 20; i++ {
					text += fmt.Sprintf("#EXTINF:0.1,\nsegment-%d.%s\n", 400+i, ext)
				}
				return text
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, playlist(10))
			}))
			defer server.Close()
			h := &subtitleHLS{root: server.URL + "/live.m3u8", live: true, playbackTimeline: newLiveHLSTimeline()}
			h.playbackTimeline.observe(playlist(0), h.root)
			segments, complete, err := h.playlist(t.Context(), 1500*time.Millisecond)
			want := int64(415)
			if fmp4 {
				want = 405 // Ten short fragments of preroll, not an unbounded history.
			}
			if err != nil || complete || len(segments) == 0 || segments[0].seq != want || segments[len(segments)-1].seq != 419 {
				t.Fatalf("bounded preroll map=%v first=%v want=%d complete=%v err=%v", fmp4, segments, want, complete, err)
			}
		})
	}
}

func TestSubtitleFMP4PCMLeavesTSContractUnchanged(t *testing.T) {
	seg := subtitleSegment{start: 10 * time.Second, dur: 2 * time.Second}
	block := make([]int16, 32000)
	for i := range block {
		block[i] = 7000
	}
	pcm, err := collectSubtitleSegmentPCM(seg, 80*time.Millisecond, nil, func(emit func(time.Duration, []int16) bool) error {
		if emit(0, block) {
			t.Fatal("non-MAP decoder did not stop at the existing EXTINF capacity")
		}
		return nil
	})
	if err != nil || pcm.Start != seg.start || pcm.End != seg.start+seg.dur || len(pcm.Samples) != 32000 {
		t.Fatalf("non-MAP contract changed: [%s,%s) n=%d err=%v", pcm.Start, pcm.End, len(pcm.Samples), err)
	}
	for i, value := range pcm.Samples {
		want := int16(7000)
		if i < 1280 {
			want = 0
		}
		if value != want {
			t.Fatalf("non-MAP offset/cap changed at sample %d", i)
		}
	}
}

func TestSubtitleFMP4PCMLegacyLiveMAPReadContract(t *testing.T) {
	// A transformed live source (for example FLV) has no shared native clock.
	// Preserve its existing EXTINF read contract at an unpublished live edge;
	// strict audio interval assembly belongs to proven shared MAP and VOD.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:22\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:0.4,\nsegment-22.m4s\n")
	}))
	defer server.Close()
	seg := subtitleSegment{
		subtitleResource: subtitleResource{url: server.URL + "/segment-22.m4s"},
		init:             subtitleResource{url: server.URL + "/init.mp4"},
		seq:              22,
		start:            15600 * time.Millisecond,
		dur:              400 * time.Millisecond,
	}
	pcm := newSubtitlePCM(seg.start-80*time.Millisecond, 395*time.Millisecond)
	for range cap(pcm.Samples) {
		pcm.Samples = append(pcm.Samples, 7000)
	}
	pcm.End = pcm.Start + time.Duration(len(pcm.Samples))*pcmTick
	h := &subtitleHLS{
		root: server.URL + "/live.m3u8", live: true,
		timeline: map[int64]time.Duration{22: seg.start},
		last:     seg, decoded: pcm,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	got, err := h.read(ctx, seg.start, seg.dur)
	if err != nil || got.Start != seg.start || got.End != seg.start+seg.dur || len(got.Samples) != 6400 {
		t.Fatalf("legacy live MAP read contract changed: [%s,%s) n=%d err=%v", got.Start, got.End, len(got.Samples), err)
	}
	for i, value := range got.Samples {
		want := int16(7000)
		if i >= 5040 {
			want = 0
		}
		if value != want {
			t.Fatalf("legacy live edge sample %d got=%d want=%d", i, value, want)
		}
	}
}
