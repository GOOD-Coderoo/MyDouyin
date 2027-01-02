package app

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	livepkg "douyin/internal/live"
)

// #2046: a grid picked in 设置 shows at once, up to 16 rooms, joins the
// toolbar and outlives the app.
func TestLiveGridFromSettings2046(t *testing.T) {
	env := newMyLiveTestEnv(t)
	a := env.a
	a.switchMode(modeLive)
	env.settle()
	pick := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(12).Background(pal.bg).Children(func() { a.liveGridRows(c, &settingsUI{c: c}) })
	}, 680, 320)
	pick.Frame()
	pick.Frame()
	for _, tc := range []struct {
		ly    liveGridLayout
		rooms int
	}{{"2+5", 7}, {"4x4", 16}} {
		if err := pick.Click(string(tc.ly)); err != nil {
			t.Fatal(err)
		}
		for i := range tc.rooms {
			a.liveOpenRoomInSlot(i, livepkg.PlatformHuya, fmt.Sprint(101+i), "", "", "", "")
		}
		env.settle()
		if l := a.ml; l.layout != tc.ly || len(l.visibleRoomSlots()) != tc.rooms {
			t.Fatalf("%s: layout %s, %d rooms", tc.ly, l.layout, len(l.visibleRoomSlots()))
		}
		shot(t, env.tt, string(tc.ly)+".png")
		a.liveSetLayout(liveLayout1x1)
		env.settle()
		if err := env.tt.Click(string(tc.ly)); err != nil || a.ml.layout != tc.ly {
			t.Fatalf("toolbar: %v, layout %s", err, a.ml.layout)
		}
	}
	pick.Frame()
	shot(t, pick, "settings.png")
	a.liveGridDraft = "3 + 4＋5"
	pick.Frame()
	if err := pick.Click("应用"); err != nil || a.ml.layout != "3+4+5" || a.current().LiveGrid != "3+4+5" {
		t.Fatalf("custom: %v, layout %s", err, a.ml.layout)
	}
	for _, bad := range []liveGridLayout{"", "0x3", "4x5", "3+", "9+8", "x", "-1+3"} {
		if bad.rows() != nil {
			t.Errorf("%q is taken for a grid", bad)
		}
	}
}

// #2052: a password room asks for its password, and plays with it.
func TestLivePasswordRoom2052(t *testing.T) {
	env := newMyLiveTestEnv(t)
	a := env.a
	a.switchMode(modeLive)
	env.backend.resolveFn = func(req livepkg.StreamRequest) error {
		if req.Password == "1234" {
			return nil
		}
		return req.PasswordError()
	}
	a.liveOpenRoomInSlot(0, livepkg.PlatformSOOP, "locked", "", "", "", "")
	env.settle()
	cell := a.ml.cells[0]
	for _, tc := range []struct {
		typed string
		shown error
	}{{"4321", livepkg.ErrRoomPassword}, {"1234", livepkg.ErrWrongPassword}} {
		if !env.tt.HasText(tc.shown.Error()) {
			t.Fatalf("no %q shown: %q", tc.shown, cell.errMsg)
		}
		shot(t, env.tt, tc.typed+".png")
		if err := env.tt.Click("房间密码"); err != nil {
			t.Fatal(err)
		}
		env.tt.Type(tc.typed)
		env.tt.Frame()
		if err := env.tt.Click("进入"); err != nil {
			t.Fatal(err)
		}
		env.settle()
	}
	if cell.errMsg != "" || cell.pl.vp == nil {
		t.Fatalf("right password: %q", cell.errMsg)
	}
}

// #2049: recordings are named by the template, and by the default's when it
// makes no name.
func TestLiveRecordFileName2049(t *testing.T) {
	v := liveRecordVars{SiteName: "虎牙", SiteID: "huya", StreamerName: "A/B", RoomID: "66", Title: "上分?",
		Time: liveRecordTime{time.Date(2027, 1, 2, 15, 4, 5, 0, time.UTC)}}
	const def = "虎牙-A_B-2027-01-02_15-04-05"
	for _, tc := range []struct {
		tmpl, want string
		bad        bool
	}{
		{"", def, false},
		{`{{ .SiteID }}_{{ .RoomID }}_{{ .Title }}_{{ now | date "20060102" }}_{{ .Time }}`, "huya_66_上分__20270102_2027-01-02_15-04-05", false},
		{"{{ .Nope }}", def, true},
		{"{{ .Title", def, true},
		{" . ", def, true},
	} {
		if got, err := liveRecordFileName(tc.tmpl, v); got != tc.want || (err != nil) != tc.bad {
			t.Errorf("%q: %q, %v", tc.tmpl, got, err)
		}
	}
	dir := t.TempDir()
	for _, want := range []string{"a.ts", "a-2.ts"} {
		f, err := createRecording(dir, "a", ".ts")
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		if got := f.Name(); got != dir+"/"+want && got != dir+`\`+want {
			t.Error(errors.New(got))
		}
	}
}
