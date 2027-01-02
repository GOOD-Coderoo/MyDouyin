package app

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	livepkg "douyin/internal/live"
)

const liveRecordNameNote = "可用 {{ .SiteName }} 平台名（虎牙、Twitch）、{{ .SiteID }} 平台标识（huya、twitch）、{{ .StreamerName }} 主播名、{{ .RoomID }} 主播 ID、{{ .Title }} 标题、{{ .Time }} 时间。自定时间格式写 {{ now | date \"20060102-1504\" }}"

// liveRecordNameRow is the recordings' file name template, with the name it
// makes now (#2049).
func (a *app) liveRecordNameRow(c *ui.Context, s *settingsUI) {
	s.row("录制文件命名", liveRecordNameNote, func() {
		ui.Column(c).Gap(6).AlignItems(ui.End).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("live-record-name"), &a.liveRecordName).Width(300).Height(28).
					Placeholder(rawStr(liveRecordNameDefault)).Label(tl("录制文件命名模板"))
				if a.liveRecordName != "" && ui.Button(c.Key("live-record-name-reset"), tl("恢复默认")).Clicked() {
					a.liveRecordName = ""
				}
			})
			sample := onOff(uiEnglish.Load(), livepkg.PlatformTwitch, livepkg.PlatformHuya)
			name, err := liveRecordFileName(a.liveRecordName, liveRecordVars{
				SiteName: livePlatformLabel(sample), SiteID: string(sample),
				StreamerName: tl("主播名"), RoomID: "660000", Title: tl("直播标题"), Time: liveRecordTime{time.Now()},
			})
			if err != nil {
				ui.Text(c, tl("模板有误，录制时会用默认命名")).FontSize(11.5).TextColor(douyinAccent).SingleLine()
			}
			rawText(c, name+".flv").FontSize(11.5).TextColor(pal.faint).SingleLine().MaxWidth(360)
		})
	})
}

// liveGridRows picks the layout that joins the toolbar's own (#2046).
func (a *app) liveGridRows(c *ui.Context, s *settingsUI) {
	s.row("宫格小画面清晰度", "一行有 3 路或更多时，小画面自动用 720P 左右的清晰度，省内存和显卡；放大、全屏或单独开窗时换回原画。手动选过清晰度的不受影响", func() {
		s.seg("liveGridQuality", "宫格小画面清晰度选择", onOff(a.liveGridFull, "始终原画", "自动降低"), []string{"自动降低", "始终原画"}, func(v string) { a.liveGridFull = v == "始终原画" })
	})
	s.row("更多宫格", "最多 16 路。数字是每行的画面数，如 2+5 是上排 2 路、下排 5 路。选中后立即切换，并加到顶栏宫格切换的末尾", func() {
		ui.Row(c).Wrap().Gap(6).Justify(ui.End).Shrink(1).MinWidth(0).MaxWidth(360).Children(func() {
			if a.biliPill(c, "live-grid-none", "不添加", a.liveGrid == "") {
				a.liveGrid = ""
			}
			for _, ly := range liveMoreLayouts {
				if a.biliPill(c, "live-grid:"+string(ly), string(ly), a.liveGrid == ly) {
					a.livePickGrid(ly)
				}
			}
		})
	})
	s.row("自定义宫格组合", "写成每行的画面数，如 3+4+5，或行数x列数，如 2x6", func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			in := ui.TextInput(c.Key("live-grid-custom"), &a.liveGridDraft).Width(140).Height(28).
				Placeholder(rawStr("3+4+5")).Label(tl("自定义宫格组合"))
			if ui.Button(c.Key("live-grid-apply"), tl("应用")).Clicked() || in.Submitted() {
				ly := liveGridLayout(strings.NewReplacer(" ", "", "X", "x", "×", "x", "＋", "+").Replace(a.liveGridDraft))
				if ly.rows() == nil {
					a.toast = "宫格要写成 3+4+5 或 2x6，最多 16 路"
				} else {
					a.livePickGrid(ly)
					a.liveGridDraft = ""
				}
			}
		})
	})
}
