package aisub

import (
	"fmt"
	"testing"
	"time"
)

func TestSharedLiveClockRecoversAfterRecognitionStall(t *testing.T) {
	// A segmented source can publish in bursts. After one long stall the
	// recognizer may rapidly catch up from cached audio. An authoritative
	// playback clock must not retain the legacy queue's delay high-water mark.
	const batches = 12
	replies := make([]string, batches)
	for i := range replies {
		replies[i] = fmt.Sprintf(`{"segments":[{"start":0,"end":4.5,"text":"batch-%02d"}]}`, i+1)
	}
	session, publish := liveClockTestSessionOnPlayback(t, true, replies...)
	publish(time.Second, 1)
	assertLiveCue(t, session, time.Second, "batch-01")
	// Playback keeps ticking during the stalled recognition request; this is
	// not a discontinuous DVR seek, which has its own cancellation contract.
	for at := 2 * time.Second; at <= 40*time.Second; at += time.Second {
		session.UpdatePlayhead(at, false)
	}
	for i := 1; i < 8; i++ {
		publish(40*time.Second, i+1)
		assertLiveCue(t, session, 40*time.Second, "")
	}
	for i := 8; i < batches; i++ {
		publish(40*time.Second, i+1)
		assertLiveCue(t, session, 40*time.Second, "batch-09")
	}
	assertLiveCue(t, session, 40499*time.Millisecond, "batch-09")
	assertLiveCue(t, session, 40500*time.Millisecond, "batch-10")
	assertLiveCue(t, session, 45*time.Second, "batch-11")
	assertLiveCue(t, session, 49500*time.Millisecond, "batch-12")
	assertLiveCue(t, session, 54*time.Second, "")
	// Choosing the current cue does not rewrite source times or discard the
	// historical transcript used by export and translation.
	cues := session.Cues()
	if len(cues) != batches || cues[0].Start != 0 || cues[batches-1].End != batches*liveChunk {
		t.Fatalf("recovery rewrote source transcript: %+v", cues)
	}
}
