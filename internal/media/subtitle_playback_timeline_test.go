//go:build (darwin && !ios) || windows || (linux && !android)

package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func playbackTimelinePlaylist(first, count int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:%d\n", first)
	for seq := first; seq < first+count; seq++ {
		fmt.Fprintf(&b, "#EXTINF:2.0,\npart-%d.ts\n", seq)
	}
	return b.String()
}

func TestSubtitlePlaybackTimelineReadsRetainedPlayingSegment(t *testing.T) {
	requireSubtitleDecoder(t)
	fixture := readSubtitleFixture(t, "../../testdata/ts/avc_aac.ts")
	served := make(chan string, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(subtitleAudioHeader) == "" {
			t.Error("subtitle request was not distinguished from playback")
		}
		if r.URL.Path == "/live.m3u8" {
			io.WriteString(w, playbackTimelinePlaylist(403, 8))
			return
		}
		if strings.HasSuffix(r.URL.Path, ".ts") {
			served <- r.URL.Path
			http.ServeContent(w, r, r.URL.Path, time.Time{}, bytes.NewReader(fixture))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	t.Cleanup(cancel)
	timeline := newLiveHLSTimeline()
	// Native playback began on 400, not the later reader's live edge. Its
	// original metadata must remain usable after 403 becomes the window head.
	timeline.observe(playbackTimelinePlaylist(400, 8), upstream.URL+"/live.m3u8")
	reader := &SubtitleAudio{ctx: ctx, cancel: cancel, hls: &subtitleHLS{
		root: upstream.URL + "/live.m3u8", live: true, playbackTimeline: timeline,
		cache: make(map[string][]byte), timeline: make(map[int64]time.Duration),
	}}
	if !reader.PlaybackTimeline() {
		t.Fatal("shared source was not advertised as playback-timed")
	}
	assertSubtitlePCM(t, reader, ctx, time.Second)
	select {
	case got := <-served:
		if got != "/part-400.ts" {
			t.Fatalf("playing at 1s fetched %s, want retained segment 400", got)
		}
	default:
		t.Fatal("missing source audio was replaced by silent padding")
	}
}

func TestSubtitlePlaybackTimelineWaitsForNativeOrigin(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/live.m3u8" {
			t.Error("audio was fetched before a native origin existed")
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, playbackTimelinePlaylist(405, 3))
	}))
	t.Cleanup(upstream.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	t.Cleanup(cancel)
	reader := &SubtitleAudio{ctx: ctx, cancel: cancel, hls: &subtitleHLS{
		root: upstream.URL + "/live.m3u8", live: true, playbackTimeline: newLiveHLSTimeline(),
		cache: make(map[string][]byte), timeline: make(map[int64]time.Duration),
	}}
	chunk, err := reader.Read(ctx, 0, time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || len(chunk.Samples) != 0 || !reader.PlaybackTimeline() {
		t.Fatalf("unobserved native origin was guessed: pcm=%d, err=%v", len(chunk.Samples), err)
	}
}
