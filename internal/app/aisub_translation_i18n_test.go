package app

import "testing"

func TestLocalTranslationGPUWarningsHaveEnglishText(t *testing.T) {
	for _, text := range []string{
		"翻译 GPU 组件未安装，当前使用 CPU，译文可能延迟；请在 AI 字幕设置中下载翻译 GPU 组件",
		"翻译 GPU 加速不可用，当前使用 CPU，译文可能延迟",
	} {
		if got := english(text); got == "" || got == text || hasHan(got) {
			t.Fatalf("local translation warning lacks English UI text: source=%q translated=%q", text, got)
		}
	}
}
