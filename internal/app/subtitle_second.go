package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"douyin/internal/tiktok"
)

// subtitleAt is a loaded track: what it says at a playback position.
type subtitleAt func(time.Duration) string

func cuesAt(cues []tiktok.SubtitleCue) subtitleAt {
	return func(at time.Duration) string { return tiktok.ActiveSubtitle(cues, at) }
}

// secondSub is 副字幕 (#2103): a track shown along with the one chosen, read
// and timed on its own. A player has nil for none, and one it lets go of while
// it loads is filled in for nobody.
type secondSub struct {
	key string     // its track's URL, or embedSubKey
	at  subtitleAt // nil while it loads
}

func (s *secondSub) is(key string) bool { return s != nil && s.key == key }

func (s *secondSub) text(at time.Duration) string {
	if s == nil || s.at == nil {
		return ""
	}
	return s.at(at)
}

// loadSecondSub makes the track key the 副字幕 in dst, of a player in session.
func (a *app) loadSecondSub(session any, dst **secondSub, key string, load func() (subtitleAt, error)) {
	sub := &secondSub{key: key}
	*dst = sub
	go func() {
		at, err := load()
		a.postTab(session, func() {
			if err == nil {
				sub.at = at
			} else if *dst == sub {
				*dst = nil
				a.toast = "字幕加载失败：" + err.Error()
			}
		})
	}()
}

func (s *secondSub) embedded() bool { return strings.HasPrefix(s.key, "embed:") }

func embedSubKey(trackNum uint64) string { return fmt.Sprintf("embed:%d", trackNum) }

// embedSecondSub reads a container's track as it plays, through whichever
// stream the player has open by then.
func embedSecondSub(provider func() tvTrackProvider, trackNum uint64) *secondSub {
	return &secondSub{key: embedSubKey(trackNum), at: func(at time.Duration) string {
		if prov := provider(); prov != nil {
			return prov.MKVSubtitleAt(trackNum, at)
		}
		return ""
	}}
}

// subRow is a track in a subtitle menu, as 副字幕.
type subRow struct {
	second    **secondSub
	key, name string
	offered   bool // another track is the one chosen, for this to go with
	load      func()
}

// subTrackRow draws row, which chooses the track, with 副 at its end where the
// track can be the 副字幕: a click turns that on or off and leaves the menu open.
func (a *app) subTrackRow(c *ui.Context, r subRow, row func() ui.Element) ui.Element {
	var pick ui.Element
	on := (*r.second).is(r.key)
	if !r.offered || r.key == "" {
		pick = row()
	} else {
		ui.Row(c.Key("sub-row:" + r.key)).FillWidth().Gap(2).AlignItems(ui.Center).Children(func() {
			pick = row().Grow(1).Shrink(1).MinWidth(0)
			b := ui.ButtonBase(c.Key("second")).Role(ui.RoleMenuItemCheckBox).Checked(on).Label(tl("副字幕：" + r.name)).
				Height(24).PaddingX(7).Radius(6).Center().FocusRing(false)
			if on || b.Hovered() || b.FocusVisible() {
				b.Background(vid.press)
			}
			b.Children(func() {
				ui.Text(c, tl("副")).FontSize(11.5).FontWeight(boldWeight(onOff(on, 700, 500))).TextColor(onOff(on, vid.accent, vid.text.Alpha(0.6))).SingleLine()
			})
			if b.Clicked() {
				if on {
					*r.second = nil
				} else {
					r.load()
				}
			}
		})
	}
	if on && pick.Clicked() { // chosen, it is no longer the second
		*r.second = nil
	}
	return pick
}

// secondSubOrder offers 副字幕在上 while there is one.
func (a *app) secondSubOrder(c *ui.Context, second *secondSub) {
	if second != nil && choice(c, "副字幕在上", a.subSecondTop).Clicked() {
		a.subSecondTop = !a.subSecondTop
	}
}

// subtitleLines draws the chosen track's lines and the 副字幕's, smaller and
// softer, under them or over them.
func (a *app) subtitleLines(c *ui.Context, size float32, second string, chosen func()) {
	if !a.subSecondTop {
		chosen()
	}
	if second != "" {
		rawText(c, second).FontSize(size * 0.8).FontWeight(500).TextColor(ui.RGBA(255, 255, 255, 0.8)).MaxLines(3).TextAlign(ui.Center).PassThrough()
	}
	if a.subSecondTop {
		chosen()
	}
}
