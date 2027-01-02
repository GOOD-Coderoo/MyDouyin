package aisub

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"douyin/internal/media"
)

func TestTranscriptionFilterCountsExplainEmptyBatch(t *testing.T) {
	chunk := media.SubtitlePCM{Start: 9500 * time.Second, End: 9500*time.Second + liveChunk}
	for _, tc := range []struct {
		name  string
		reply transcription
		want  cueFilterStats
	}{
		{"raw_empty", transcription{}, cueFilterStats{}},
		{"blank", transcription{Segments: []transcriptionSegment{{Start: 0, End: 1, Text: "  "}}}, cueFilterStats{RawSegments: 1, DropEmpty: 1}},
		{"no_speech", transcription{Segments: []transcriptionSegment{{Start: 0, End: 1, Text: "private spoken line", NoSpeech: .9}}}, cueFilterStats{RawSegments: 1, NonemptySegments: 1, DropNoSpeech: 1}},
		{"zero_time", transcription{Segments: []transcriptionSegment{{Start: 1, End: 1, Text: "private spoken line"}}}, cueFilterStats{RawSegments: 1, NonemptySegments: 1, DropInvalidTime: 1}},
		{"outside", transcription{Segments: []transcriptionSegment{{Start: 4.5, End: 6, Text: "private spoken line"}}}, cueFilterStats{RawSegments: 1, NonemptySegments: 1, DropOutsideInput: 1}},
		{"fallback", transcription{Text: "private spoken line"}, cueFilterStats{Accepted: 1, TextFallback: true}},
		{"partial", transcription{Segments: []transcriptionSegment{{Start: 4.2, End: 7, Text: "private spoken line"}}}, cueFilterStats{RawSegments: 1, NonemptySegments: 1, Accepted: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cues, got := tc.reply.cuesWithStats(chunk)
			if got != tc.want || len(cues) != got.Accepted {
				t.Fatalf("filter counts=%+v, want %+v; cues=%d", got, tc.want, len(cues))
			}
			if strings.Contains(fmt.Sprintf("%+v", got), "private spoken line") {
				t.Fatal("filter metadata retained transcript text")
			}
			for _, cue := range cues {
				if cue.Start < chunk.Start || cue.End > chunk.End || cue.End <= cue.Start {
					t.Fatalf("source cue escaped input: %+v", cue)
				}
			}
		})
	}
}

func TestTranscriptionFilterRejectsNonfiniteTimes(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		for _, segment := range []transcriptionSegment{{Start: value, End: 1, Text: "sample"}, {Start: 0, End: value, Text: "sample"}} {
			cues, stats := (transcription{Segments: []transcriptionSegment{segment}}).cuesWithStats(media.SubtitlePCM{End: liveChunk})
			if len(cues) != 0 || stats.DropInvalidTime != 1 {
				t.Fatalf("nonfinite time accepted: %+v", stats)
			}
		}
	}
}

func TestTranscriptionDiagnosticCountersPreserveFiniteCueBehavior(t *testing.T) {
	// The diagnostic release must retain the finite-input filtering contract
	// from sync.6. This independent expectation intentionally has no counters,
	// context windows, stitching or playback scheduling.
	var checked int
	for _, origin := range []time.Duration{0, 1520 * time.Millisecond, 9500 * time.Second} {
		for _, length := range []time.Duration{time.Second, liveChunk, vodChunk} {
			chunk := media.SubtitlePCM{Start: origin, End: origin + length}
			for _, start := range []float64{-2, -.1, 0, .25, 4.2, 4.5, 6} {
				for _, end := range []float64{-1, 0, .2, 1, 4.5, 7} {
					for _, text := range []string{"", "  ", "  ordinary caption  "} {
						for _, noSpeech := range []float64{0, .79, .8, .98} {
							segment := transcriptionSegment{Start: start, End: end, Text: text, NoSpeech: noSpeech}
							var want []Cue
							clean := strings.TrimSpace(text)
							if clean != "" && noSpeech < .8 && end > start && end > 0 && start < length.Seconds() {
								from := origin + time.Duration(max(0, start)*float64(time.Second))
								to := origin + time.Duration(min(length.Seconds(), end)*float64(time.Second))
								if to > from {
									want = []Cue{{Start: from, End: to, Text: clean}}
								}
							}
							got, counts := (transcription{Segments: []transcriptionSegment{segment}}).cuesWithStats(chunk)
							if !slices.Equal(got, want) || counts.Accepted != len(want) {
								t.Fatalf("diagnostic counters changed finite input: origin=%s length=%s segment=%+v got=%+v want=%+v", origin, length, segment, got, want)
							}
							classified := counts.Accepted + counts.DropEmpty + counts.DropNoSpeech + counts.DropInvalidTime + counts.DropOutsideInput
							if counts.RawSegments != 1 || classified != 1 || counts.NonemptySegments != 1-counts.DropEmpty || counts.TextFallback {
								t.Fatalf("segment classification lost or double-counted an input: %+v", counts)
							}
							checked++
						}
					}
				}
			}
		}
	}
	if checked != 4536 {
		t.Fatalf("finite-input contract grid unexpectedly changed: %d", checked)
	}
}
