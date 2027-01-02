package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"douyin/internal/bili"
)

// #2095: PageDown and PageUp turn the comments showing, in B 站 before its
// 下一集, which has the same key and keeps it once the comments close.
func TestCommentPageKeys2095(t *testing.T) {
	t.Parallel()
	a, tt, bp := commentsApp1527(t, &stubBiliService{})
	bp.detail.Pages = []bili.Page{{CID: 3001, Index: 1, Duration: time.Minute}, {CID: 3002, Index: 2, Duration: time.Minute}}
	settle := func() {
		for range 3 {
			tt.Frame()
			tt.Advance(time.Second)
		}
		tt.Frame()
	}
	settle()
	first := func() int { f, _ := bp.comments.list.Visible(); return f }
	tt.Key(0, ui.KeyPageDown)
	settle()
	down := first()
	if down == 0 || bp.partIdx != 0 {
		t.Fatalf("PageDown over the comments: first row %d, part %d", down, bp.partIdx)
	}
	tt.Key(0, ui.KeyPageUp)
	settle()
	if first() != 0 || bp.partIdx != 0 {
		t.Fatalf("PageUp: first row %d, part %d", first(), bp.partIdx)
	}
	bp.drawerOpen = false
	settle()
	if a.scrollables.comments != nil {
		t.Fatal("the comments closed still take the keys")
	}
	tt.Key(0, ui.KeyPageDown)
	settle()
	if bp.partIdx != 1 {
		t.Fatalf("PageDown with the comments closed: part %d, want 下一集", bp.partIdx)
	}
}

// 抖音's comments turn by the same keys, and the video stays.
func TestCommentPageKeysDouyin2095(t *testing.T) {
	t.Parallel()
	e := sheetTabsEnv(t, 420, false)
	sh := e.a.sheet
	for len(sh.items) < 60 {
		sh.items = append(sh.items, sh.items[0])
		sh.items[len(sh.items)-1].ID = ""
	}
	e.settle()
	idx := e.a.cur().idx
	e.tt.Key(0, ui.KeyPageDown)
	for range 3 {
		e.tt.Advance(time.Second)
		e.settle()
	}
	if f, _ := sh.list.Visible(); f == 0 || e.a.cur().idx != idx {
		t.Fatalf("PageDown: first row %d, video %d → %d", f, idx, e.a.cur().idx)
	}
}

// #2093: I pressed leaves 沉浸播放 or goes back to it; held, it shows the
// controls until let go of and leaves the setting alone.
func TestImmersiveKey2093(t *testing.T) {
	t.Parallel()
	p := stub("推荐", 1)
	vp, err := ui.NewVideoPlayer(portraitGreen{})
	if err != nil {
		t.Fatal(err)
	}
	p.list[0].v.Duration, p.list[0].loading, p.list[0].vp = time.Minute, false, vp
	a := withRoots(&app{pages: []*page{p}})
	tt := newTester(a)
	bar := func() bool {
		tt.Advance(controlsHideAfter + 300*time.Millisecond)
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()
		_, ok := tt.Find("进度")
		return ok
	}
	want := func(when string, shows, kept bool) {
		t.Helper()
		if got := bar(); got != shows || a.keepOverlay != kept {
			t.Fatalf("%s: bar %v, keepOverlay %v; want %v, %v", when, got, a.keepOverlay, shows, kept)
		}
	}
	tt.Move(500, 300)
	tt.Frame()
	want("idle", false, false)
	tt.Key(0, ui.KeyI)
	tt.Frame()
	want("pressed", true, true)
	shot(t, tt, "immersive-off.png")
	tt.KeyDown(ui.KeyI)
	tt.Frame()
	want("held out of it", false, true)
	tt.KeyUp(ui.KeyI)
	tt.Frame()
	want("let go of", true, true)
	tt.Key(0, ui.KeyI)
	tt.Frame()
	want("pressed again", false, false)
	tt.KeyDown(ui.KeyI)
	tt.Frame()
	want("held in it", true, false)
	tt.KeyUp(ui.KeyI)
	tt.Frame()
	want("let go of", false, false)

	// The bar's button, in 更多 at this width.
	tt.Move(500, 320)
	tt.Frame()
	for _, label := range []string{"更多播放选项", "退出沉浸播放"} {
		if err := tt.Click(label); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		tt.Frame()
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
	}
	shot(t, tt, "immersive-more.png")
	if !a.keepOverlay {
		t.Fatal("the bar's button did not leave 沉浸播放")
	}
}

// #2087: with 侧边栏自动收起 off the dock stays open and the page starts right
// of it; the button on its edge folds it, and both are kept.
func TestDockKeep2087(t *testing.T) {
	t.Parallel()
	a := withRoots(&app{pages: []*page{stub("推荐", 2)}, settingsFile: t.TempDir() + "/settings.json"})
	tt := newTesterSized(a, 1440, 900)
	settle := func() {
		tt.Frame()
		tt.Advance(time.Second)
		tt.Frame()
	}
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		tt.Move(900, 300)
		settle()
	}
	settle()
	before, _ := tt.Find("@作者")
	click("设置")
	click("外观与窗口")
	clickScrolled(t, tt, "侧边栏自动收起开关")
	a.settingsOpen = false
	tt.Move(900, 300)
	settle()
	open, _ := tt.Find("@作者")
	if got := open.X - before.X; got != dockExpandedW-dockCollapsedW {
		t.Fatalf("kept open: the page moved %v, want %v", got, dockExpandedW-dockCollapsedW)
	}
	fold := railButton(t, tt, "收起侧边栏")
	if fold.X+fold.W > a.pageLeft() {
		t.Fatalf("the fold button %+v is over the page at %v", fold, a.pageLeft())
	}
	shot(t, tt, "dock-open-wide.png")
	tt.SetSize(minWinW, minWinH)
	settle()
	shot(t, tt, "dock-open-narrow.png")
	click("收起侧边栏")
	if now, _ := tt.Find("@作者"); now.X != before.X {
		t.Fatalf("folded: the page at %v, want %v", now.X, before.X)
	}
	shot(t, tt, "dock-folded-narrow.png")
	flushTestSettings(t, a)
	next := &app{}
	next.loadSettings(a.settingsFile)
	if !next.dockKeep || !next.dockFolded {
		t.Fatalf("read back: keep %v, folded %v", next.dockKeep, next.dockFolded)
	}

	// The other pages, drawn for the eye: covers, 引力场 and B 站's player.
	a.dockFolded = false
	for _, sz := range [][2]int{{1440, 900}, {minWinW, minWinH}} {
		tt.SetSize(sz[0], sz[1])
		for name, pg := range map[string]*page{"grid": a.picks, "orbit": a.home} {
			a.pages = []*page{pg}
			settle()
			shot(t, tt, "dock-"+name+onOff(sz[0] > 1000, "-wide.png", "-narrow.png"))
		}
	}
	b, btt, bp := commentsApp1527(t, &stubBiliService{})
	b.dockKeep, bp.drawerOpen = true, true
	for _, sz := range [][2]int{{1440, 900}, {minWinW, minWinH}} {
		btt.SetSize(sz[0], sz[1])
		btt.Move(500, 300)
		btt.Frame()
		btt.Advance(time.Second)
		btt.Frame()
		shot(t, btt, "dock-bili"+onOff(sz[0] > 1000, "-wide.png", "-narrow.png"))
	}
}
