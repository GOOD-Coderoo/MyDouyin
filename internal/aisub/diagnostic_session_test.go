package aisub

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"douyin/internal/media"
)

func TestLiveSessionDiagnosticsCaptureActualRecognitionInput(t *testing.T) {
	t.Setenv(sessionDiagnosticEnv, t.TempDir())
	// This explicit diagnostic path synchronously creates two files and renames
	// their directory before publishing. Give it a bounded disk-I/O budget under
	// cross-package contention, not the pure in-memory clock tests' 5s budget.
	// Publication still waits for the real event; a timeout retains session
	// progress and all goroutine stacks instead of silently accepting no record.
	const budget = 15 * time.Second
	session, publish := liveClockTestSessionOnPlaybackWithBudget(t, true, budget, liveClockFirstReply)
	diagnostic := session.(*subtitleSession).diagnostics
	if diagnostic == nil {
		t.Fatal("explicit diagnostic launch did not start a recorder")
	}
	started := time.Now()
	publish(6*time.Second, 2)
	t.Logf("diagnostic recording and publication completed in %s (budget %s)", time.Since(started), budget)
	dir := filepath.Join(diagnostic.dir, "chunk-001")
	wav, err := os.ReadFile(filepath.Join(dir, "audio.wav"))
	if err != nil {
		t.Fatal(err)
	}
	const samples = int(liveChunk * 16000 / time.Second)
	if len(wav) != 44+samples*2 || string(wav[:4]) != "RIFF" {
		t.Fatalf("diagnostic PCM has the wrong length: %d", len(wav))
	}
	for i := range samples {
		want := int16((i%81 - 40) * 60)
		if got := int16(binary.LittleEndian.Uint16(wav[44+2*i:])); got != want {
			t.Fatalf("diagnostic changed recognition sample %d: %d, want %d", i, got, want)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record diagnosticRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if !record.Live || record.ChunkStart != 0 || record.ChunkEnd != liveChunk || record.SampleCount != samples {
		t.Fatalf("incorrect source interval in diagnostic: %+v", record)
	}
	if record.Timing.PlayheadAfter != 6*time.Second || record.Timing.ReadStarted.IsZero() || record.Timing.ReadFinished.Before(record.Timing.ReadStarted) || record.Timing.RecognizedAt.Before(record.Timing.ReadFinished) {
		t.Fatalf("incorrect clock observations: %+v", record.Timing)
	}
	if !record.Timing.PlaybackTimeline || record.Timing.PlaybackClock.Mode != "shared_ready" || record.Timing.PlaybackClock.SegmentCount != 8 || record.Timing.PlaybackClock.FirstSeq == nil || *record.Timing.PlaybackClock.FirstSeq != 400 {
		t.Fatalf("actual playback clock was not captured: %+v", record.Timing)
	}
	if len(record.Transcription.Segments) != 2 || record.Transcription.Segments[0].Text != "first" || record.Transcription.Segments[1].Text != "second" {
		t.Fatalf("diagnostic did not retain the actual recognition reply: %+v", record.Transcription)
	}
}

type diagnosticRecordGateAudio struct {
	subtitleAudio
	recognized chan struct{}
	clockReads int
}

func (*diagnosticRecordGateAudio) PlaybackTimeline() bool { return true }

func (a *diagnosticRecordGateAudio) PlaybackTimelineDiagnostics() media.SubtitlePlaybackTimelineDiagnostics {
	a.clockReads++
	if a.clockReads == 2 {
		// The first query is session startup. The second is sampled after ASR
		// returned successfully and immediately before the diagnostic record.
		close(a.recognized)
	}
	return media.SubtitlePlaybackTimelineDiagnostics{Mode: "shared_ready"}
}

func TestLiveSessionDiagnosticsPublicationWaitsForRecordAndHonorsCancellation(t *testing.T) {
	for _, cancelBeforeRecord := range []bool{false, true} {
		name := "publish_after_record"
		if cancelBeforeRecord {
			name = "cancel_before_record"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			d := newTestSessionDiagnostics(t, StreamSource{Live: true})
			// Hold the real record boundary, not an artificial latency sleep.
			// ASR may finish, but publication cannot precede diagnostic completion.
			d.mu.Lock()
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(d.mu.Unlock) }
			defer release()
			recognized, published := make(chan struct{}), make(chan struct{}, 1)
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_, _ = io.Copy(io.Discard, r.Body)
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(liveClockFirstReply))}, nil
			})}
			s := &subtitleSession{ctx: ctx, cancel: cancel, store: NewCueStore(), live: true, wake: make(chan struct{}, 1),
				status: Status{Kind: StatusPreparing}, diagnostics: d}
			s.onUpdate = func() {
				st, _, _ := s.Snapshot(0)
				if st.Kind == StatusRunning {
					select {
					case published <- struct{}{}:
					default:
					}
				}
			}
			reads := 0
			open := func(context.Context, StreamSource) (subtitleAudio, error) {
				return &diagnosticRecordGateAudio{recognized: recognized, subtitleAudio: subtitleAudioFunc(func(readCtx context.Context, at, length time.Duration) (media.SubtitlePCM, error) {
					reads++
					if reads > 1 {
						<-readCtx.Done()
						return media.SubtitlePCM{}, readCtx.Err()
					}
					pcm := make([]int16, length*media.SubtitleSampleRate/time.Second)
					for i := range pcm {
						pcm[i] = int16((i%81 - 40) * 60)
					}
					return media.SubtitlePCM{Start: at, End: at + length, Samples: pcm}, nil
				})}, nil
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				s.run(Config{BaseURL: "http://fixture.invalid", TranslateMode: TranslateOff}.Normalized(), StreamSource{Live: true, Client: client}, open, nil)
			}()
			t.Cleanup(func() {
				s.Close()
				release()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("session did not exit after releasing the diagnostic record boundary")
				}
			})
			s.UpdatePlayhead(0, false)
			select {
			case <-recognized:
			case <-ctx.Done():
				t.Fatal("recognition did not finish before the diagnostic boundary: ", ctx.Err())
			}
			if st, _, _ := s.Snapshot(0); st.Kind != StatusPreparing || st.CueCount != 0 || st.AheadTo != 0 || len(published) != 0 {
				t.Fatalf("session published before its diagnostic record: %+v", st)
			}
			if cancelBeforeRecord {
				s.Close()
			}
			release()
			if !cancelBeforeRecord {
				select {
				case <-published:
				case <-ctx.Done():
					t.Fatal("session did not publish after completing its diagnostic record: ", ctx.Err())
				}
				s.Close()
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("session did not stop after record release and cancellation")
			}
			want := 2
			if cancelBeforeRecord {
				want = 0
			}
			if got := len(s.Cues()); got != want || cancelBeforeRecord && len(published) != 0 {
				t.Fatalf("late record violated cancellation: cues=%d, want=%d, running_updates=%d", got, want, len(published))
			}
			r, _, wav := readDiagnosticRecord(t, d, "chunk-001")
			if r.SampleCount != int(liveChunk*media.SubtitleSampleRate/time.Second) || len(r.Transcription.Segments) != 2 || len(wav) != 44+2*r.SampleCount {
				t.Fatalf("record release lost exact recognition input: samples=%d segments=%d wav_bytes=%d", r.SampleCount, len(r.Transcription.Segments), len(wav))
			}
		})
	}
}

type clockDiagnosticTestAudio struct {
	subtitleAudio
	diagnostic media.SubtitlePlaybackTimelineDiagnostics
}

func (a clockDiagnosticTestAudio) PlaybackTimelineDiagnostics() media.SubtitlePlaybackTimelineDiagnostics {
	return a.diagnostic
}

func TestPlaybackClockDiagnosticsPreservesUnavailableReason(t *testing.T) {
	want := media.SubtitlePlaybackTimelineDiagnostics{Mode: "legacy", Reason: "manifest_map", SegmentCount: 8}
	if got := playbackClockDiagnostics(clockDiagnosticTestAudio{diagnostic: want}); got != want {
		t.Fatalf("unavailable clock cause was lost: got %+v, want %+v", got, want)
	}
	if got := playbackClockDiagnostics(nil); got.Mode != "legacy" || got.Reason != "no_playback_timeline" {
		t.Fatalf("unknown audio was incorrectly described as aligned: %+v", got)
	}
}

func TestLegacyLiveSnapshotDoesNotAddPersistentCalibrationWarning(t *testing.T) {
	for _, kind := range []StatusKind{StatusPreparing, StatusRunning, StatusError} {
		for _, detail := range []string{"", "读取音频失败", "字幕翻译暂不可用，请检查翻译服务设置"} {
			s := &subtitleSession{live: true, store: NewCueStore(), status: Status{Kind: kind, Detail: detail}}
			for range 3 {
				status, cue, ok := s.Snapshot(0)
				if status.Detail != detail || ok || cue.Text != "" {
					t.Fatalf("legacy idle snapshot added a banner or hid the actual status: kind=%v detail=%q status=%+v cue=%+v visible=%v", kind, detail, status, cue, ok)
				}
			}
		}
	}
}
