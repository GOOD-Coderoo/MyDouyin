package pandatv

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"douyin/internal/live"
)

// TestLiveProbe walks the real site: hot, search, status, then the stream down
// to one media segment. PandaTV refuses to play for some networks; the
// "stream" step fails there, saying so, and passes only on a real segment.
func TestLiveProbe(t *testing.T) {
	if os.Getenv("PANDATV_LIVE") != "1" {
		t.Skip("set PANDATV_LIVE=1 to run the live PandaTV probe")
	}
	hc := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
	c := NewClient(hc)
	c.AutoProxy = func(raw string) bool {
		r, _ := http.NewRequest(http.MethodPost, raw, nil)
		u, err := http.ProxyFromEnvironment(r)
		return err == nil && u != nil
	}
	rooms, more, err := c.HotRooms(t.Context(), 1)
	if err != nil || len(rooms) == 0 {
		t.Fatalf("hot rooms: %v", err)
	}
	t.Logf("hot: %d rooms, more=%v, first=%+v", len(rooms), more, rooms[0])
	page2, _, err := c.HotRooms(t.Context(), 2)
	t.Logf("hot page 2: %d rooms, %v", len(page2), err)

	t.Run("search", func(t *testing.T) {
		found, err := c.Search(t.Context(), rooms[0].Anchor, 10)
		if err != nil || len(found) == 0 {
			t.Fatalf("search %q: %d rooms, %v", rooms[0].Anchor, len(found), err)
		}
		t.Logf("search %q: %d rooms, first=%s", rooms[0].Anchor, len(found), found[0].RoomID)
	})
	t.Run("status", func(t *testing.T) {
		st, err := c.CheckStatus(t.Context(), rooms[0].RoomID)
		if err != nil || st.State == live.StateOffline {
			t.Fatalf("status = %+v, %v", st, err)
		}
		t.Logf("status = %+v", st)
		if _, err := c.CheckStatus(t.Context(), "zzqqnotexist99"); !errors.Is(err, ErrRoomNotFound) {
			t.Fatalf("missing room: %v", err)
		}
	})
	t.Run("stream", func(t *testing.T) {
		plan, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: rooms[0].RoomID, AutoHighest: true})
		if err != nil {
			t.Fatalf("resolve %s: %v", rooms[0].RoomID, err)
		}
		if plan.MediaClient != nil {
			t.Log("proxy blocked, using direct HLS")
			hc = plan.MediaClient
		}
		get := func(u string) (*url.URL, string) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range plan.Headers {
				req.Header.Set(k, v)
			}
			resp, err := hc.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if err != nil || resp.StatusCode != http.StatusOK || len(body) == 0 {
				t.Fatalf("status %d, %d bytes, %v", resp.StatusCode, len(body), err)
			}
			return resp.Request.URL, string(body)
		}
		base, playlist := get(plan.HlsURL)
		for line := range strings.Lines(playlist) {
			if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
				seg, err := base.Parse(line)
				if err != nil {
					t.Fatal(err)
				}
				_, body := get(seg.String())
				t.Logf("qualities=%+v segment 200, %d bytes", plan.Qualities, len(body))
				return
			}
		}
		t.Fatal("no segment in playlist")
	})
}
