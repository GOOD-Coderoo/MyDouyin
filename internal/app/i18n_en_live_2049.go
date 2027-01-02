package app

func init() {
	// Recording names (#2049).
	enText["录制文件命名"] = "Recording file name"
	enText["录制文件命名模板"] = "Recording file name template"
	enText[liveRecordNameNote] = "Use {{ .SiteName }} site name (Twitch; in Chinese for Chinese sites), {{ .SiteID }} site ID (huya, twitch), {{ .StreamerName }} streamer, {{ .RoomID }} streamer ID, {{ .Title }} title, {{ .Time }} time. For your own time format, write {{ now | date \"20060102-1504\" }}"
	enText["模板有误，录制时会用默认命名"] = "This template doesn't work. Recordings will use the default name"
	enText["主播名"] = "Streamer"
	enText["直播标题"] = "Title"
	// Hall areas (#2048).
	enText["台湾"] = "Taiwan"
	enText["东南亚"] = "Southeast Asia"
	// Grids (#2046, #2020).
	enText["宫格小画面清晰度"] = "Small pane quality"
	enText["宫格小画面清晰度选择"] = "Small pane quality"
	enText["一行有 3 路或更多时，小画面自动用 720P 左右的清晰度，省内存和显卡；放大、全屏或单独开窗时换回原画。手动选过清晰度的不受影响"] = "With 3 or more rooms in a row, small panes play at about 720p to save memory and GPU. Enlarged, full screen or in its own window, a room returns to source quality. Rooms whose quality you picked stay as they are"
	enText["自动降低"] = "Lower automatically"
	enText["始终原画"] = "Always source"
	enText["更多宫格"] = "More grids"
	enText["最多 16 路。数字是每行的画面数，如 2+5 是上排 2 路、下排 5 路。选中后立即切换，并加到顶栏宫格切换的末尾"] = "Up to 16 rooms. Numbers are panes per row: 2+5 is 2 on top, 5 below. Picking one switches to it and adds it to the end of the toolbar's grids"
	enText["不添加"] = "None"
	enText["自定义宫格组合"] = "Custom grid"
	enText["写成每行的画面数，如 3+4+5，或行数x列数，如 2x6"] = "Panes per row, such as 3+4+5, or rows x columns, such as 2x6"
	enText["宫格要写成 3+4+5 或 2x6，最多 16 路"] = "Write a grid as 3+4+5 or 2x6, up to 16 rooms"
	enText["%d 路同看 (%s)"] = "%d Rooms (%s)"
	// Linux without its video decoders (#1929).
	enText["系统缺少视频解码插件"] = "Video decoder plugins are missing"
	enText["系统缺少 %s 的 GStreamer 插件。请在终端运行 %s ，装好后重启应用。（%s）"] = "GStreamer has no plugins for %s. Run %s in a terminal, then restart the app. (%s)"
	// Password and fan rooms (#2052).
	enText["密码房"] = "Password room"
	enText["房间密码"] = "Room password"
	enText["进入"] = "Enter"
	enText["该直播间设有密码，请输入密码后进入"] = "This room has a password. Enter it to watch"
	enText["直播间密码不正确，请重新输入"] = "Wrong room password. Try again"
	enText["该直播间设有密码且限 19+，请先登录已完成成人认证的 SOOP 账号"] = "This 19+ room has a password. First sign in to a SOOP account that passed age verification"
	enText["该直播间仅限粉丝或付费观众，请先登录 PandaTV 账号"] = "This room is for fans or paying viewers. Sign in to PandaTV first"
	enText["当前 PandaTV 账号没有该粉丝房的观看权限，请先在官网送出爱心取得资格，再回来重试"] = "This PandaTV account can't watch this fan room. Get access by sending hearts on the PandaTV site, then retry"
}
