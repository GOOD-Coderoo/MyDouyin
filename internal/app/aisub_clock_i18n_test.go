package app

import "testing"

func TestAISubClockMessagesHaveEnglishTranslations(t *testing.T) {
	for _, text := range []string{
		"AI 字幕正在追赶播放，暂不显示过时字幕",
		"HLS 音频分段时间或音画偏移超出支持范围",
		"直播字幕无法确认与播放画面的分段时间对应，请重新打开当前直播",
		"直播分段或时间基准已改变，请重新打开当前直播以对齐字幕",
		"当前直播封装不支持已校准的字幕时间轴",
		"直播字幕请求的分段已超出可确认的时间轴范围，请跳转到当前直播或重新打开字幕",
	} {
		if got := english(text); got == text || got == "" || hasHan(got) {
			t.Errorf("subtitle clock message has no complete English translation: %q -> %q", text, got)
		}
	}
}
