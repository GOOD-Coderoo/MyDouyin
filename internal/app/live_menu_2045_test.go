package app

import (
	"slices"
	"testing"

	livepkg "douyin/internal/live"

	"github.com/egoist/mygo/ui"
)

// #2045: a pane copies the address it plays from its header, in the place of
// 互换, and from its menu, which opens the room in the browser too.
func TestLiveCopyStream2045(t *testing.T) {
	env := liveGridWithLines(t, liveLayout2x2)
	a, cell := env.a, env.a.ml.cells[1]
	var copied, opened string
	old := copyText
	t.Cleanup(func() { copyText = old })
	copyText = func(s string) error { copied = s; return nil }
	a.openExternalURL = func(u string) error { opened = u; return nil }

	env.tt.SetSize(1900, 1000)
	env.tt.Move(1400, 200)
	env.settle()
	var btn, pop ui.Rect
	for _, n := range env.tt.AccessAll() {
		switch {
		case n.Name == "与主画面互换":
			t.Error("the header still swaps")
		case n.Name == "复制直播流" && n.Bounds.Y < 110 && n.Bounds.X > btn.X:
			btn = n.Bounds
		case n.Name == "独立窗口播放" && n.Bounds.Y < 110 && n.Bounds.X > pop.X:
			pop = n.Bounds
		}
	}
	if btn.W == 0 || btn.X >= pop.X || pop.X-btn.X > 30 {
		t.Fatalf("复制直播流 at %+v, 独立窗口播放 at %+v", btn, pop)
	}
	env.tt.ClickAt(btn.X+btn.W/2, btn.Y+btn.H/2)
	env.settle()
	if copied == "" || copied != cell.activeURL {
		t.Fatalf("copied %q, playing %q", copied, cell.activeURL)
	}

	copied = ""
	env.tt.RightClickAt(1400, 300)
	env.settle()
	menu := env.tt.Menu()
	i := slices.Index(menu, "复制直播间链接")
	if i < 1 || menu[i-1] != "复制直播流" || menu[i+1] != "浏览器打开直播间" {
		t.Fatalf("menu %q", menu)
	}
	saveLiveShot(t, env.tt, "2045-grid-menu")
	if err := env.tt.ChooseMenuItem("复制直播流"); err != nil || copied != cell.activeURL {
		t.Fatalf("copied %q: %v", copied, err)
	}
	env.tt.RightClickAt(1400, 300)
	env.settle()
	if err := env.tt.ChooseMenuItem("浏览器打开直播间"); err != nil || opened != cell.liveWatchURL() {
		t.Fatalf("opened %q: %v", opened, err)
	}
}

// #2039: SOOP's and PandaTV's streamers show their ID in the color chosen, and
// a channel's menu copies both and opens its room.
func TestLiveStreamerID2039(t *testing.T) {
	env := newMyLiveTestEnv(t)
	a := env.a
	l := a.ensureLive()
	for _, ch := range []livepkg.Channel{
		{Platform: livepkg.PlatformSOOP, RoomID: "soopstar1", Name: "감스트"},
		{Platform: livepkg.PlatformPandaTV, RoomID: "pandagirl2027", Name: "一个名字特别特别长的熊猫主播"},
		{Platform: livepkg.PlatformHuya, RoomID: "660000", Name: "虎牙主播"},
	} {
		ch.Group, ch.RemarkLocked, ch.GroupLocked = "综合", true, true
		if _, _, err := l.follows.Add(ch); err != nil {
			t.Fatal(err)
		}
		env.backend.statuses[string(ch.Platform)+":"+ch.RoomID] = livepkg.RoomStatus{Platform: ch.Platform, RoomID: ch.RoomID, Anchor: ch.Name, Title: "直播中", State: livepkg.StateLive, StartedAt: env.clock}
	}
	a.switchMode(modeLive)
	env.settle()
	if !env.tt.HasText("(soopstar1)") || !env.tt.HasText("(pandagirl2027)") || env.tt.HasText("(660000)") {
		t.Fatalf("IDs shown: %q", env.tt.Texts())
	}
	var copied, opened string
	old := copyText
	t.Cleanup(func() { copyText = old })
	copyText = func(s string) error { copied = s; return nil }
	a.openExternalURL = func(u string) error { opened = u; return nil }
	menu := func(item string) {
		t.Helper()
		if err := env.tt.RightClick("(soopstar1)"); err != nil {
			t.Fatal(err)
		}
		env.settle()
		saveLiveShot(t, env.tt, "2039-follow-menu")
		if err := env.tt.ChooseMenuItem(item); err != nil {
			t.Fatalf("%v in %q", err, env.tt.Menu())
		}
	}
	menu("复制主播名称+ID")
	menu("浏览器打开直播间")
	if copied != "감스트 soopstar1" || opened != "https://play.sooplive.com/soopstar1" {
		t.Fatalf("copied %q, opened %q", copied, opened)
	}

	a.openSettings(settingsChannels)
	a.settingsQuery = "主播 ID"
	env.settle()
	saveLiveShot(t, env.tt, "2039-setting")
	if err := env.tt.Click("主播 ID 颜色 紫色"); err != nil {
		t.Fatalf("%v in %q", err, env.tt.Texts())
	}
	s := a.current()
	if s.LiveIDColor != "#8b5cf6" {
		t.Fatalf("saved %q", s.LiveIDColor)
	}
	a.liveIDColor = ""
	a.applySettings(s, false, "")
	if a.liveIDColor != "#8b5cf6" {
		t.Fatal("not read back")
	}
	a.settingsOpen = false
	env.settle()
	saveLiveShot(t, env.tt, "2039-purple")
}
