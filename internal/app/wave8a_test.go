package app

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"douyin/internal/dy"
	livepkg "douyin/internal/live"
	"douyin/internal/tiktok"
)

// #1963: a like TikTok holds back goes through by itself with nothing shown;
// one still held after a while brings the page up, and is undone once the
// user closes it.
func TestTikTokLikeVerifiesUnseen1963(t *testing.T) {
	every, quiet := ttVerifyEvery, ttQuietVerify
	ttVerifyEvery, ttQuietVerify = 5*time.Millisecond, 60*time.Millisecond
	t.Cleanup(func() { ttVerifyEvery, ttQuietVerify = every, quiet })

	p := stub("推荐", 1)
	p.list[0].v = dy.Video{ID: "42", Author: "作者", Likes: 10}
	ready(t, p.list[0])
	s := p.list[0]
	a := withRoots(&app{pages: []*page{p}, posted: make(chan func(), 8), signedIn: true})
	a.tt = &tiktok.Client{}
	a.ttWeb.a = a
	const prompt = "请在页面中完成 TikTok 验证（按 Esc 可关闭）"
	opened := ""
	a.ttWeb.openFn = func(u string) error { opened = u; return nil }
	var calls, held atomic.Int32
	a.setLiked = func(string, bool) error {
		if calls.Add(1) <= held.Load() {
			return fmt.Errorf("%w (empty)", tiktok.ErrVerify)
		}
		return nil
	}
	tt := newTester(a)

	held.Store(2)
	if err := tt.Click("点赞"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a, tt, func() bool {
		if a.ttWeb.layout || !s.v.Liked || tt.HasText(prompt) {
			t.Fatalf("a hold that lifts by itself was shown: layout %v liked %v %q", a.ttWeb.layout, s.v.Liked, tt.Texts())
		}
		return !s.liking
	})
	if calls.Load() != 3 || s.v.Likes != 11 || !strings.HasSuffix(opened, "/video/42") {
		t.Fatalf("sent %d times, %d likes, page %q", calls.Load(), s.v.Likes, opened)
	}

	held.Store(1 << 30)
	if err := tt.Click("取消点赞"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a, tt, func() bool { return a.ttWeb.layout })
	tt.Frame()
	if !tt.HasText(prompt) || s.v.Liked {
		t.Fatalf("held for good: %q liked %v", tt.Texts(), s.v.Liked)
	}
	a.escape()
	waitFor(t, a, tt, func() bool { return !s.liking })
	if !s.v.Liked || s.v.Likes != 11 || a.ttWeb.verifying {
		t.Fatalf("after closing the page: liked %v, %d likes, verifying %v", s.v.Liked, s.v.Likes, a.ttWeb.verifying)
	}
}

// #1842: X's own pages keep WebView2's user agent; Google's popup on them,
// and other plugins' login pages, keep the Firefox one Google accepts.
func TestXLoginUserAgent1842(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ goos, url, want string }{
		{"windows", "https://x.com/i/flow/login?redirect_after_login=%2F", ""},
		{"windows", "https://twitter.com/i/oauth2/authorize", ""},
		{"windows", "https://accounts.google.com/gsi/select?client_id=x.com", ytVerifyFirefoxUA},
		{"windows", "https://www.reddit.com/login/", ytVerifyFirefoxUA},
		{"windows", "https://notx.com/login", ytVerifyFirefoxUA},
		{"darwin", "https://x.com/i/flow/login", ""},
		{"linux", "https://x.com/i/flow/login", ""},
	} {
		if got := pluginLoginPageOptions(mygo.PageOptions{}, tc.goos, "", tc.url).UserAgent; got != tc.want {
			t.Errorf("%s %s: user agent %q, want %q", tc.goos, tc.url, got, tc.want)
		}
	}
}

// #2020: a small pane asks for less than 原画, and for 原画 once enlarged.
func TestLiveSmallPanesAskForLess2020(t *testing.T) {
	env := newMyLiveTestEnv(t)
	a := env.a
	a.switchMode(modeLive)
	env.backend.plans["soop:abc"] = livepkg.StreamPlan{
		Platform: livepkg.PlatformSOOP, RoomID: "abc", State: livepkg.StateLive, HlsURL: "https://example.com/abc.m3u8",
		Qualities: []livepkg.Quality{{ID: "original", Label: "原画"}, {ID: "hd", Label: "720P", Active: true}},
	}
	highest := func(how string, want bool, calls int) {
		t.Helper()
		env.settle()
		env.backend.mu.Lock()
		defer env.backend.mu.Unlock()
		if req, n := env.backend.lastRequest, env.backend.resolveCalls["soop:abc"]; req.AutoHighest != want || n != calls {
			t.Fatalf("%s: highest %v after %d requests, want %v after %d", how, req.AutoHighest, n, want, calls)
		}
	}
	a.liveSetLayout(liveLayout3x3)
	a.liveOpenRoomInSlot(0, livepkg.PlatformSOOP, "abc", "", "", "", "")
	highest("九宫格", false, 1)
	a.liveToggleMaximize(0)
	highest("enlarged", true, 2)
	a.liveToggleMaximize(0)
	highest("back in the grid", false, 3)
	a.liveGridFull = true
	highest("始终原画", true, 4)
	a.liveGridFull = false
	a.liveSetLayout(liveLayout2x2)
	highest("四宫格", true, 4)
	a.livePickQuality(0, livepkg.Quality{ID: "original"})
	a.liveSetLayout(liveLayout3x3)
	env.settle()
	if got := env.backend.lastRequest.QualityID; got != "original" || env.backend.resolveCalls["soop:abc"] != 5 {
		t.Fatalf("a quality picked by hand was dropped: %q", got)
	}
}
