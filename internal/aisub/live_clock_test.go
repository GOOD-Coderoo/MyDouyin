package aisub

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"douyin/internal/media"
)

const liveClockFirstReply = `{"segments":[{"start":0,"end":2,"text":"first"},{"start":2,"end":4.5,"text":"second"}]}`
const liveClockNextReply = `{"segments":[{"start":0,"end":4.5,"text":"third"}]}`

// Drive real session publication with an explicit playback clock. Recognition
// completes only when publish is called, without sleeping to simulate latency.
func liveClockTestSession(t *testing.T, replies ...string) (Session, func(time.Duration, int)) {
	t.Helper()
	return liveClockTestSessionOnPlayback(t, false, replies...)
}

type playbackClockTestAudio struct{ subtitleAudio }

func (playbackClockTestAudio) PlaybackTimeline() bool { return true }

func (playbackClockTestAudio) PlaybackTimelineDiagnostics() media.SubtitlePlaybackTimelineDiagnostics {
	first := int64(400)
	return media.SubtitlePlaybackTimelineDiagnostics{Mode: "shared_ready", SegmentCount: 8, FirstSeq: &first}
}

func liveClockTestSessionOnPlayback(t *testing.T, playbackTimed bool, replies ...string) (Session, func(time.Duration, int)) {
	t.Helper()
	return liveClockTestSessionOnPlaybackWithBudget(t, playbackTimed, 5*time.Second, replies...)
}

func liveClockTestSessionOnPlaybackWithBudget(t *testing.T, playbackTimed bool, budget time.Duration, replies ...string) (Session, func(time.Duration, int)) {
	t.Helper()
	started := time.Now()
	if deadline, ok := t.Deadline(); ok {
		budget = min(budget, time.Until(deadline)-time.Second)
	}
	if budget <= 0 {
		t.Fatal("insufficient test deadline for a live subtitle session")
	}
	var requests, pcmReady atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		i := int(requests.Add(1)) - 1
		if i >= len(replies) {
			t.Error("unexpected live transcription request")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, replies[i])
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	t.Cleanup(cancel)
	reads, release := make(chan struct{}, 1), make(chan struct{})
	updates := make(chan struct{}, 1)
	engine := subtitleEngine{openAudio: func(context.Context, StreamSource) (subtitleAudio, error) {
		read := subtitleAudioFunc(func(ctx context.Context, at, length time.Duration) (media.SubtitlePCM, error) {
			if length != liveChunk {
				t.Errorf("live read length = %s, want %s", length, liveChunk)
			}
			select {
			case reads <- struct{}{}:
			case <-ctx.Done():
				return media.SubtitlePCM{}, ctx.Err()
			}
			select {
			case <-release:
			case <-ctx.Done():
				return media.SubtitlePCM{}, ctx.Err()
			}
			pcm := make([]int16, length*media.SubtitleSampleRate/time.Second)
			for i := range pcm {
				pcm[i] = int16((i%81 - 40) * 60)
			}
			pcmReady.Add(1)
			return media.SubtitlePCM{Start: at, End: at + length, Samples: pcm}, nil
		})
		if playbackTimed {
			return playbackClockTestAudio{read}, nil
		}
		return read, nil
	}}
	session, err := engine.Start(ctx, Config{BaseURL: server.URL, TranslateMode: TranslateOff}, StreamSource{Live: true, Client: server.Client()}, func() {
		select {
		case updates <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	session.UpdatePlayhead(0, false)
	failWait := func(phase string, at time.Duration) {
		t.Helper()
		st, _, _ := session.Snapshot(at)
		stack := make([]byte, 64<<10)
		n := runtime.Stack(stack, true)
		t.Fatalf("live subtitle wait failed during %s: context=%v elapsed=%s budget=%s pcm_ready=%d asr_requests=%d status=%+v\ngoroutines:\n%s",
			phase, ctx.Err(), time.Since(started), budget, pcmReady.Load(), requests.Load(), st, stack[:n])
	}
	var published int
	return session, func(at time.Duration, count int) {
		t.Helper()
		select {
		case <-reads:
		case <-ctx.Done():
			failWait("audio read start", at)
		}
		session.UpdatePlayhead(at, false)
		select {
		case release <- struct{}{}:
		case <-ctx.Done():
			failWait("audio read release", at)
		}
		published++
		for {
			st, _, _ := session.Snapshot(at)
			if st.CueCount == count && st.AheadTo >= time.Duration(published)*liveChunk {
				return
			}
			select {
			case <-updates:
			case <-ctx.Done():
				failWait("recognition/diagnostic write/publication", at)
			}
		}
	}
}

func assertLiveCue(t *testing.T, session Session, at time.Duration, want string) {
	t.Helper()
	st, cue, ok := session.Snapshot(at)
	if st.Kind != StatusRunning || ok != (want != "") || ok && cue.Text != want {
		t.Errorf("at %s: got cue=%q visible=%v status=%+v, want %q", at, cue.Text, ok, st, want)
	}
}

func TestLivePlaybackTimelineUsesCurrentSpokenLine(t *testing.T) {
	session, publish := liveClockTestSessionOnPlayback(t, true, liveClockFirstReply)
	publish(3*time.Second, 2)
	// On an authoritative playback timeline, the first line has finished. Do
	// not turn a late recognition result into a new first line at player 3s.
	assertLiveCue(t, session, 3*time.Second, "second")
	assertLiveCue(t, session, 4400*time.Millisecond, "second")
	assertLiveCue(t, session, 4500*time.Millisecond, "")
	assertLiveCue(t, session, 6*time.Second, "")
}

func TestLivePlaybackTimelineNeverReplaysExpiredRecognition(t *testing.T) {
	session, publish := liveClockTestSessionOnPlayback(t, true, liveClockFirstReply, liveClockNextReply)
	publish(6*time.Second, 2)
	assertLiveCue(t, session, 6*time.Second, "")
	publish(7*time.Second, 3)
	assertLiveCue(t, session, 7*time.Second, "third")
	assertLiveCue(t, session, 9*time.Second, "")
}

func TestLivePlaybackTimelineWakesLookaheadScheduler(t *testing.T) {
	for _, mapped := range []bool{false, true} {
		s := &subtitleSession{live: true, playbackTimed: mapped, ready: true, wake: make(chan struct{}, 1)}
		s.UpdatePlayhead(time.Second, false)
		if got := len(s.wake) > 0; got != mapped {
			t.Fatalf("playback timeline=%v: scheduler wake=%v", mapped, got)
		}
	}
}

func TestLiveSubtitlesUseOnePlaybackClock(t *testing.T) {
	session, publish := liveClockTestSession(t, liveClockFirstReply)
	// The first two lines arrive after the player has passed both their starts.
	publish(3*time.Second, 2)
	assertLiveCue(t, session, 3*time.Second, "first")
	assertLiveCue(t, session, 4900*time.Millisecond, "first")
	assertLiveCue(t, session, 5*time.Second, "second")
	assertLiveCue(t, session, 7400*time.Millisecond, "second")
	assertLiveCue(t, session, 7500*time.Millisecond, "")
	assertLiveCue(t, session, 20*time.Second, "")
	// Presentation delay must not rewrite the source timestamps used by exports.
	cues := session.Cues()
	if len(cues) != 2 || cues[0].Start != 0 || cues[0].End != 2*time.Second || cues[1].Start != 2*time.Second || cues[1].End != liveChunk {
		t.Fatalf("source cue timestamps changed: %+v", cues)
	}
}

func TestLiveSubtitlesAheadOfPlaybackDoNotReplay(t *testing.T) {
	session, publish := liveClockTestSession(t, liveClockFirstReply)
	publish(0, 2)
	assertLiveCue(t, session, 0, "first")
	assertLiveCue(t, session, 2*time.Second, "second")
	assertLiveCue(t, session, liveChunk, "")
	assertLiveCue(t, session, 10*time.Second, "")
}

func TestLiveNewBatchPreservesUnreadCues(t *testing.T) {
	session, publish := liveClockTestSession(t, liveClockFirstReply, liveClockNextReply)
	publish(6*time.Second, 2)
	assertLiveCue(t, session, 6*time.Second, "first")
	// A fast next recognition result must not reset the display to the new batch.
	publish(7*time.Second, 3)
	assertLiveCue(t, session, 7*time.Second, "first")
	assertLiveCue(t, session, 8*time.Second, "second")
	assertLiveCue(t, session, 10400*time.Millisecond, "second")
	assertLiveCue(t, session, 10500*time.Millisecond, "third")
	assertLiveCue(t, session, 14900*time.Millisecond, "third")
	assertLiveCue(t, session, 15*time.Second, "")
}

func TestLiveLateBatchResumesWithoutReplayingOldCues(t *testing.T) {
	session, publish := liveClockTestSession(t, liveClockFirstReply, liveClockNextReply)
	publish(6*time.Second, 2)
	assertLiveCue(t, session, 8*time.Second, "second")
	assertLiveCue(t, session, 15*time.Second, "")
	// After a slow request, play the late result without reviving the old batch.
	publish(15*time.Second, 3)
	assertLiveCue(t, session, 15*time.Second, "third")
	assertLiveCue(t, session, 19400*time.Millisecond, "third")
	assertLiveCue(t, session, 19500*time.Millisecond, "")
}

func TestLiveLateBatchPlaysAllLinesInOrder(t *testing.T) {
	const reply = `{"segments":[{"start":0,"end":2,"text":"third"},{"start":2,"end":4.5,"text":"fourth"}]}`
	session, publish := liveClockTestSession(t, liveClockFirstReply, reply)
	publish(6*time.Second, 2)
	assertLiveCue(t, session, 6*time.Second, "first")
	assertLiveCue(t, session, 8*time.Second, "second")
	assertLiveCue(t, session, 14*time.Second, "")
	publish(14*time.Second, 4)
	assertLiveCue(t, session, 14*time.Second, "third")
	assertLiveCue(t, session, 15900*time.Millisecond, "third")
	assertLiveCue(t, session, 16*time.Second, "fourth")
	assertLiveCue(t, session, 18400*time.Millisecond, "fourth")
	assertLiveCue(t, session, 18500*time.Millisecond, "")
}

func TestLiveSubtitlesKeepGapsAndIgnoreEmptyResults(t *testing.T) {
	const reply = `{"segments":[{"start":0,"end":1,"text":"first"},{"start":2,"end":3,"text":"second"}]}`
	session, publish := liveClockTestSession(t, reply, `{"text":""}`)
	publish(6*time.Second, 2)
	assertLiveCue(t, session, 6*time.Second, "first")
	assertLiveCue(t, session, 7*time.Second, "")
	// A batch with no recognized lines cannot reset the current display.
	publish(7500*time.Millisecond, 2)
	assertLiveCue(t, session, 7500*time.Millisecond, "")
	assertLiveCue(t, session, 8*time.Second, "second")
	assertLiveCue(t, session, 9*time.Second, "")
	assertLiveCue(t, session, 20*time.Second, "")
}

func TestLiveTranslationBackfillDoesNotResetClock(t *testing.T) {
	session, publish := liveClockTestSession(t, liveClockFirstReply)
	publish(6*time.Second, 2)
	assertLiveCue(t, session, 7*time.Second, "first")
	s := session.(*subtitleSession)
	if !s.store.SetTranslation(0, "first", "translated first") {
		t.Fatal("translation did not find source cue")
	}
	_, cue, ok := session.Snapshot(7 * time.Second)
	if !ok || cue.Text != "first" || cue.Translated != "translated first" {
		t.Fatalf("translation backfill changed current cue: %+v, visible=%v", cue, ok)
	}
	assertLiveCue(t, session, 8*time.Second, "second")
	assertLiveCue(t, session, 10500*time.Millisecond, "")
}

func TestVODSubtitlesStillFollowMediaTimeAndBackwardSeek(t *testing.T) {
	session := &subtitleSession{store: NewCueStore(), status: Status{Kind: StatusRunning}}
	session.store.Append(Cue{Start: 0, End: 2 * time.Second, Text: "first"}, Cue{Start: 2 * time.Second, End: 4 * time.Second, Text: "second"})
	assertLiveCue(t, session, time.Second, "first")
	assertLiveCue(t, session, 3*time.Second, "second")
	assertLiveCue(t, session, 4*time.Second, "")
	assertLiveCue(t, session, time.Second, "first")
}

func TestLiveCueClockFollowsPlaybackNotWallTime(t *testing.T) {
	var clock liveCueClock
	clock.append([]Cue{{Start: 0, End: 4 * time.Second}}, 10*time.Second)
	for range 10 {
		if got := clock.position(11 * time.Second); got != time.Second {
			t.Fatalf("paused playhead advanced subtitle clock to %s", got)
		}
	}
	if got := clock.position(12 * time.Second); got != 2*time.Second {
		t.Fatalf("resumed clock = %s, want 2s", got)
	}
	// While there are unread lines, another recognition result must not move it.
	clock.append([]Cue{{Start: 4 * time.Second, End: 8 * time.Second}}, 12*time.Second)
	if got := clock.position(12 * time.Second); got != 2*time.Second {
		t.Fatalf("new batch moved clock to %s", got)
	}
}

func TestLiveCueClockFutureAndOverlappingResults(t *testing.T) {
	var clock liveCueClock
	clock.append(nil, 0)
	if clock.ready || clock.position(time.Second) != time.Second {
		t.Fatal("empty result initialized the live clock")
	}
	clock.append([]Cue{{Start: 2 * time.Second, End: 4 * time.Second}}, 0)
	if clock.position(time.Second) != time.Second || clock.position(3*time.Second) != 3*time.Second {
		t.Fatal("early recognition introduced unnecessary subtitle delay")
	}
	// A late overlapping batch cannot move back into already completed lines.
	clock.append([]Cue{{Start: 3 * time.Second, End: 6 * time.Second}}, 10*time.Second)
	if got := clock.position(10 * time.Second); got != 4*time.Second {
		t.Fatalf("late overlapping result rewound clock to %s", got)
	}
	if got := clock.position(11 * time.Second); got != 5*time.Second {
		t.Fatalf("overlapping result did not advance: %s", got)
	}
}
