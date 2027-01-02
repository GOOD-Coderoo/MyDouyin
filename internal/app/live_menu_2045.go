package app

import (
	"cmp"
	"slices"

	livepkg "douyin/internal/live"

	"github.com/egoist/mygo/ui"
)

// liveMenu gives el a right-click menu smaller than the system's (#2045),
// whose size an app cannot set: MyGo draws it in the window.
func liveMenu(el ui.Element, build func(*ui.Menu)) ui.Element {
	return el.PopoverMenu(build, ui.PopoverMenuOptions{
		Panel: func(panel ui.Element) {
			panel.Background(pal.popover).Border(1, pal.cardBorder).Radius(8).MinWidth(150)
		},
		Item: func(item ui.Element) { item.FontSize(12).Padding(4, 8).Radius(5) },
	})
}

// liveLinkItems are the items of a room's menu that hand the room on.
func (a *app) liveLinkItems(m *ui.Menu, cell *liveCell) {
	if m.Item(tl("复制直播流")).Disabled(cell.activeURL == "").Chosen() {
		a.liveCopy(cell, cell.activeURL, "已复制直播流")
	}
	if m.Item(tl("复制直播间链接")).Chosen() {
		a.liveCopy(cell, cell.liveWatchURL(), "已复制直播间链接")
	}
	if m.Item(tl("浏览器打开直播间")).Chosen() {
		a.openInBrowser(cell.liveWatchURL())
	}
}

// liveCopy copies text and says so in the window cell plays in.
func (a *app) liveCopy(cell *liveCell, text, done string) {
	if err := copyText(text); err != nil {
		done = "复制失败：" + err.Error()
	}
	if cell.owner != nil {
		cell.owner.toast = done
	} else {
		a.toast = done
	}
}

// liveChannelMenu is the right-click menu of a channel in 我的订阅 (#2039).
func (a *app) liveChannelMenu(ch livepkg.Channel, room liveChanDrag) func(*ui.Menu) {
	open := a.liveRoomMenu(room)
	return func(m *ui.Menu) {
		open(m)
		m.Separator()
		if m.Item(tl("复制主播名称+ID")).Chosen() {
			a.biliCopy(ch.Name+" "+ch.RoomID, "已复制主播名称和 ID")
		}
		if m.Item(tl("浏览器打开直播间")).Chosen() {
			a.openInBrowser(livepkg.CanonicalURL(ch.Platform, cmp.Or(room.VideoID, ch.RoomID)))
		}
	}
}

// liveShowsID reports whether 我的订阅 shows the account ID after the names of
// p's streamers: Korean streamers go by it.
func liveShowsID(p livepkg.Platform) bool {
	return p == livepkg.PlatformSOOP || p == livepkg.PlatformPandaTV
}

// liveIDColors are the colors of that ID to choose from, the first the default.
var liveIDColors = []browserGroupColorPreset{
	{label: "绿色", hex: "#10b981"},
	{label: "蓝色", hex: "#3b82f6"},
	{label: "紫色", hex: "#8b5cf6"},
	{label: "粉色", hex: "#ec4899"},
	{label: "红色", hex: "#ef4444"},
	{label: "橙色", hex: "#ea580c"},
}

// normalizeLiveIDColor is hex, or "" for the default and what is not offered.
func normalizeLiveIDColor(hex string) string {
	if slices.ContainsFunc(liveIDColors[1:], func(p browserGroupColorPreset) bool { return p.hex == hex }) {
		return hex
	}
	return ""
}

func (a *app) liveIDColorRow(s *settingsUI) {
	s.row("主播 ID 颜色", "「我的订阅」里 SOOP 和 PandaTV 主播名后面的账户 ID 用这个颜色", func() {
		cur := cmp.Or(a.liveIDColor, liveIDColors[0].hex)
		ui.Row(s.c).Gap(2).AlignItems(ui.Center).Children(func() {
			for _, p := range liveIDColors {
				if colorSwatch(s.c, "live-id-color"+p.hex, tl("主播 ID 颜色")+" "+tl(p.label), tl(p.label), ui.Hex(p.hex), cur == p.hex) {
					a.liveIDColor = normalizeLiveIDColor(p.hex)
					a.saveSettings()
				}
			}
		})
	})
}

func init() {
	enText["复制直播流"] = "Copy stream URL"
	enText["已复制直播流"] = "Stream URL copied"
	enText["复制当前直播流地址"] = "Copy the URL of the stream playing"
	enText["浏览器打开直播间"] = "Open live room in browser"
	enText["复制主播名称+ID"] = "Copy streamer name + ID"
	enText["已复制主播名称和 ID"] = "Streamer name and ID copied"
	enText["主播 ID 颜色"] = "Streamer ID color"
	enText["「我的订阅」里 SOOP 和 PandaTV 主播名后面的账户 ID 用这个颜色"] = "Color of the account ID after SOOP and PandaTV streamer names in My subscriptions"
}
