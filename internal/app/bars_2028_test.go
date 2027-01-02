package app

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"douyin/internal/hg"
	"douyin/internal/hub"
)

// YouTube's bar has 清屏 and the local folders, in 更多 in a narrow window,
// without cutting its time short (#2028).
func TestYTBarFolders2028(t *testing.T) {
	a, tt, _ := ytPlayerHarness(t, filepath.Join(t.TempDir(), "settings.json"), nil, nil)
	yp := ytOpenAndWait(t, a, tt, "dQw4w9WgXcQ")
	yp.paused = true
	a.theater = true
	for _, tc := range []struct {
		w    int
		more bool
	}{{1500, false}, {700, true}} {
		tt.SetSize(tc.w, 700)
		for range 8 {
			tt.Frame()
		}
		if _, more := tt.Find("更多播放选项"); more != tc.more {
			t.Fatalf("%d wide: 更多 %v, want %v; %q", tc.w, more, tc.more, tt.Texts())
		}
		if tc.more {
			openBarMore(t, tt)
		}
		shotTo(t, tt, fmt.Sprintf("2028-yt-%d", tc.w))
		full, _ := tt.Find("全屏")
		if full.X+full.W > float32(tc.w) {
			t.Errorf("%d wide: 全屏 at %+v is past the edge", tc.w, full)
		}
		if _, ok := tt.Find("清屏"); !ok {
			t.Errorf("%d wide: no 清屏", tc.w)
		}
		clickAll(t, tt, "选择本地收藏夹")
		if !a.bookmarkPick.open || a.bookmarkPick.item.Source != hub.YouTube || a.bookmarkPick.item.ID != yp.video.ID {
			t.Fatalf("%d wide: the picker has %+v", tc.w, a.bookmarkPick)
		}
		a.bookmarkPick.open, yp.moreOpen = false, false
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
	}
}

// 红果's narrow bar has what it leaves out in 更多, the local folders too.
func TestHGBarFolders2028(t *testing.T) {
	svc := &playerStubHGService{resolveFn: func(_ context.Context, epID string) (hg.Playback, error) {
		return hg.Playback{EpisodeID: epID, Duration: 90 * time.Second, ExpiresAt: time.Now().Add(10 * time.Minute),
			Streams: []hg.Stream{{Definition: "1080p", Codec: "h264", URL: "https://cdn.example/" + epID + ".mp4", Height: 1080}}}, nil
	}}
	a, tt, _, _ := newHGPlayerTestEnv(t, svc, 90*time.Second)
	a.hub, _ = hub.OpenLog("")
	a.switchMode(modeHongguo)
	tt.Frame()
	a.hgOpenPlayer(hg.Series{ID: "ser", Title: "短剧"}, []hg.Episode{{ID: "ep-1", Index: 1, Duration: 90 * time.Second}}, 0)
	waitUntil(t, a, tt, "player ready", func() bool { return a.hg.player != nil && a.hg.player.pl.vp != nil && !a.hg.player.loading })
	a.hg.player.paused, a.theater = true, true
	tt.SetSize(760, 620)
	tt.Frame()
	a.hg.player.drawerOpen = false
	tt.Frame()
	tt.Frame()
	openBarMore(t, tt)
	shotTo(t, tt, "2028-hg")
	clickAll(t, tt, "选择本地收藏夹")
	if it := a.bookmarkPick.item; !a.bookmarkPick.open || it.Source != hub.Hongguo || it.ID != "ser" {
		t.Fatalf("the picker has %+v", a.bookmarkPick)
	}
}
