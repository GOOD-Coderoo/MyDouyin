package app

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// 沉浸播放 from the player (#2093): its key and the bar's button switch the
// setting, and the key held past boostHoldDelay switches it only until let go
// of, as the held 快捷键提示 show.

// overlaysKept reports whether the controls stay over what plays: 沉浸播放 is
// off, or its key is held while it is on.
func (a *app) overlaysKept() bool { return a.keepOverlay != !a.immersiveAt.IsZero() }

func (a *app) toggleImmersive() { a.keepOverlay = !a.keepOverlay }

func (a *app) immersiveState() string { return onOff(a.keepOverlay, "已关闭", "已开启") }

func (a *app) immersiveKeys(c *ui.Context) {
	for _, k := range a.bound(actImmersive).combos {
		c.OnShortcut(k.mods, k.key, func() {
			if !c.ShortcutRepeated() {
				a.immersiveAt = c.Now()
				c.Invalidate()
			}
		})
	}
}

// immersiveRelease ends a held key: one let go of soon was a press, which
// keeps what it switched to.
func (a *app) immersiveRelease(c *ui.Context) {
	if a.immersiveAt.IsZero() || anyKeyDown(c, a.bound(actImmersive).combos) {
		return
	}
	if c.Now().Sub(a.immersiveAt) < boostHoldDelay {
		a.toggleImmersive()
		a.indicate("沉浸播放", a.immersiveState())
	}
	a.immersiveAt = time.Time{}
}

// immersiveButton is 沉浸播放 on a player's bar.
func (a *app) immersiveButton(c *ui.Context, key string) {
	on := !a.keepOverlay
	label := onOff(on, "退出沉浸播放", "进入沉浸播放")
	b := iconButton(c.Key(key), iconImmersive, 16, onOff(on, vid.accent, white), label).Tooltip(tl(label))
	a.keyBadge(c, b, actImmersive)
	if b.Clicked() {
		a.toggleImmersive()
	}
}
