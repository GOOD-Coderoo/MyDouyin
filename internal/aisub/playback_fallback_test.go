package aisub

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"douyin/internal/media"
)

type recoveringPlaybackTestAudio struct {
	subtitleAudio
	shared atomic.Bool
	reason string
}

func (a *recoveringPlaybackTestAudio) PlaybackTimeline() bool { return a.shared.Load() }
func (a *recoveringPlaybackTestAudio) PlaybackTimelineDiagnostics() media.SubtitlePlaybackTimelineDiagnostics {
	if a.shared.Load() {
		return media.SubtitlePlaybackTimelineDiagnostics{Mode: "shared_ready"}
	}
	return media.SubtitlePlaybackTimelineDiagnostics{Mode: "legacy", Reason: a.reason}
}

func TestLivePlaybackTimelineFallbackContinuesWithoutPersistentBanner(t *testing.T) {
	for _, reason := range []string{"manifest_discontinuity", "segment_identity", "history_expired"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			reads := make(chan time.Duration, 1)
			release := make(chan struct{})
			updates := make(chan struct{}, 1)
			var calls int
			audio := &recoveringPlaybackTestAudio{reason: reason}
			audio.shared.Store(true)
			audio.subtitleAudio = subtitleAudioFunc(func(readCtx context.Context, at, length time.Duration) (media.SubtitlePCM, error) {
				select {
				case reads <- at:
				case <-readCtx.Done():
					return media.SubtitlePCM{}, readCtx.Err()
				}
				select {
				case <-release:
				case <-readCtx.Done():
					return media.SubtitlePCM{}, readCtx.Err()
				}
				calls++
				if calls == 2 {
					audio.shared.Store(false)
				}
				pcm := make([]int16, length*media.SubtitleSampleRate/time.Second)
				for i := range pcm {
					pcm[i] = int16((i%81 - 40) * 60)
				}
				return media.SubtitlePCM{Start: at, End: at + length, Samples: pcm}, nil
			})
			var requests atomic.Int32
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_, _ = io.Copy(io.Discard, r.Body)
				text := "old shared"
				if n := requests.Add(1); n == 2 {
					text = "first recovered"
				} else if n > 2 {
					text = "second recovered"
				}
				body := `{"segments":[{"start":0,"end":4.5,"text":"` + text + `"}]}`
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			engine := subtitleEngine{openAudio: func(context.Context, StreamSource) (subtitleAudio, error) { return audio, nil }}
			session, err := engine.Start(ctx, Config{BaseURL: "http://fixture.invalid", TranslateMode: TranslateOff}, StreamSource{Live: true, Client: client}, func() {
				select {
				case updates <- struct{}{}:
				default:
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(session.Close)
			s := session.(*subtitleSession)
			session.UpdatePlayhead(0, false)
			publish := func(wantStart, at time.Duration, wantCount int) {
				t.Helper()
				select {
				case start := <-reads:
					if start != wantStart {
						t.Fatalf("clock transition skipped or reread a chunk: start=%s want=%s", start, wantStart)
					}
				case <-ctx.Done():
					t.Fatal("audio read did not start: ", ctx.Err())
				}
				session.UpdatePlayhead(at, false)
				select {
				case release <- struct{}{}:
				case <-ctx.Done():
					t.Fatal("audio read did not continue: ", ctx.Err())
				}
				for {
					st, _, _ := session.Snapshot(at)
					if st.Kind == StatusError {
						t.Fatalf("recoverable clock transition ended the session: %+v", st)
					}
					if st.CueCount == wantCount && st.AheadTo >= wantStart+liveChunk {
						return
					}
					select {
					case <-updates:
					case <-ctx.Done():
						t.Fatalf("recovered publication stalled: %+v, %v", st, ctx.Err())
					}
				}
			}
			publish(0, 3*time.Second, 1)
			store := s.store
			publish(liveChunk, 6*time.Second, 1)
			s.mu.Lock()
			shared, seek := s.playbackTimed, s.liveSeek
			s.mu.Unlock()
			if shared || seek || s.store != store {
				t.Fatal("downgrade retained shared state or replaced the synchronized store")
			}
			status, cue, visible := session.Snapshot(6 * time.Second)
			if !visible || cue.Text != "first recovered" || status.Detail != "" || len(session.Cues()) != 1 {
				t.Fatalf("legacy result inherited stale cues or a persistent banner: %+v %+v %v cues=%+v", status, cue, visible, session.Cues())
			}
			publish(2*liveChunk, 8*time.Second, 2)
			status, cue, visible = session.Snapshot(10500 * time.Millisecond)
			if !visible || cue.Text != "second recovered" || status.Kind != StatusRunning || status.Detail != "" {
				t.Fatalf("second recovered block was not displayed on the legacy queue clock: %+v %+v %v", status, cue, visible)
			}
			if d := playbackClockDiagnostics(audio); d.Mode != "legacy" || d.Reason != reason || d.FirstSeq != nil {
				t.Fatalf("recovery diagnostics claimed shared calibration: %+v", d)
			}
		})
	}
}
