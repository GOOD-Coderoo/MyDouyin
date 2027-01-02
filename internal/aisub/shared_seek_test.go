package aisub

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"douyin/internal/media"
)

func TestSharedLiveClockCancelsObsoleteDVRRead(t *testing.T) {
	for _, mapped := range []bool{false, true} {
		for _, positions := range [][2]time.Duration{{0, 9500 * time.Second}, {9500 * time.Second, 60 * time.Second}} {
			ctx, cancel := context.WithCancel(t.Context())
			s := &subtitleSession{live: true, playbackTimed: mapped, ready: true, at: positions[0], wake: make(chan struct{}, 1), window: timeRange{positions[0], positions[0] + lookAhead + 2*time.Second}, stopWork: cancel}
			s.UpdatePlayhead(positions[1], false)
			if got := ctx.Err() != nil; got != mapped {
				t.Errorf("mapped=%v position %s -> %s: cancelled=%v, want %v", mapped, positions[0], positions[1], got, mapped)
			}
			cancel()
		}
	}
}

func TestSharedLiveClockFollowsNativeDVRStartupAndBackwardSeek(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{"segments":[{"start":0,"end":4.5,"text":"current"}]}`)
	}))
	defer server.Close()
	type request struct {
		ctx     context.Context
		at      time.Duration
		release chan struct{}
	}
	requests := make(chan request, 4)
	engine := subtitleEngine{openAudio: func(context.Context, StreamSource) (subtitleAudio, error) {
		read := subtitleAudioFunc(func(readCtx context.Context, at, length time.Duration) (media.SubtitlePCM, error) {
			req := request{ctx: readCtx, at: at, release: make(chan struct{})}
			select {
			case requests <- req:
			case <-readCtx.Done():
				return media.SubtitlePCM{}, readCtx.Err()
			}
			select {
			case <-req.release:
			case <-readCtx.Done():
				return media.SubtitlePCM{}, readCtx.Err()
			}
			samples := make([]int16, int(length*media.SubtitleSampleRate/time.Second))
			for i := range samples {
				samples[i] = int16((i%81 - 40) * 60)
			}
			return media.SubtitlePCM{Start: at, End: at + length, Samples: samples}, nil
		})
		return playbackClockTestAudio{read}, nil
	}}
	session, err := engine.Start(ctx, Config{BaseURL: server.URL, TranslateMode: TranslateOff}, StreamSource{Live: true, Client: server.Client()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	next := func(at time.Duration) request {
		t.Helper()
		select {
		case req := <-requests:
			if req.at != at {
				t.Fatalf("read starts at %s, want actual playback %s", req.at, at)
			}
			return req
		case <-ctx.Done():
			t.Fatal("no read at updated native playback position")
			return request{}
		}
	}
	session.UpdatePlayhead(0, false)
	first := next(0)
	// Media Foundation can report zero while opening before its first actual
	// picture arrives near the head of a long DVR manifest.
	session.UpdatePlayhead(9500*time.Second, false)
	select {
	case <-first.ctx.Done():
	case <-ctx.Done():
		t.Fatal("startup read at zero was not cancelled")
	}
	current := next(9500 * time.Second)
	close(current.release)
	waitForSubtitle(t, ctx, func() bool {
		_, cue, ok := session.Snapshot(9501 * time.Second)
		return ok && cue.Start == 9500*time.Second
	})
	inflight := next(9500*time.Second + liveChunk)
	session.UpdatePlayhead(60*time.Second, false)
	select {
	case <-inflight.ctx.Done():
	case <-ctx.Done():
		t.Fatal("read before backward DVR seek was not cancelled")
	}
	back := next(60 * time.Second)
	close(back.release)
	waitForSubtitle(t, ctx, func() bool {
		_, cue, ok := session.Snapshot(61 * time.Second)
		return ok && cue.Start == 60*time.Second
	})
	cues := session.Cues()
	if len(cues) != 2 {
		t.Fatalf("DVR reposition lost an already recognized transcript or published cancelled audio: %+v", cues)
	}
}
