package app

// #2095, #2093 and #2087.
var enTextWave11A = map[string]string{
	"评论区向上翻页（评论区打开时）": "Comments: page up (while open)",
	"评论区向下翻页（评论区打开时）": "Comments: page down (while open)",
	"评论上翻": "Comments up",
	"评论下翻": "Comments down",

	"进入 / 退出沉浸播放，按住临时切换": "Turn immersive playback on / off; hold to switch for a moment",
	"进入沉浸播放": "Turn on immersive playback",
	"退出沉浸播放": "Turn off immersive playback",

	"侧边栏自动收起":   "Fold the sidebar automatically",
	"侧边栏自动收起开关": "Fold the sidebar automatically toggle",
	"鼠标移开后左侧栏收起为图标。关闭后固定展开，页面自动让出宽度，也可点侧栏边缘的按钮手动收起或展开": "The left sidebar folds to icons when the mouse leaves it. Off, it stays open with the page beside it, and the button on its edge folds or opens it",
	"展开侧边栏": "Expand the sidebar",
	"收起侧边栏": "Fold the sidebar",
}

func init() { enText = mergeEnText(enText, enTextWave11A) }
