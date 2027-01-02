package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"douyin/internal/yt"
)

// An English track YouTube gives only with a PO token shows, and in Chinese
// (#2007); one it does not give at all says so, and is not marked as on.
func TestYTSubtitlesAskAgainWithAPoToken2007(t *testing.T) {
	a, tt, _ := ytPlayerHarness(t, filepath.Join(t.TempDir(), "settings.json"), nil, nil)
	a.prepareYTSABR = func(_ context.Context, _ yt.Service, ws *yt.WatchSession) (string, []byte, error) {
		return ws.ServerABRURL, []byte(ws.VideoID), nil
	}
	svc := a.yt.svc.(*stubYTService)
	svc.fetchSubFn = func(_ context.Context, tr yt.SubtitleTrack) ([]yt.SubtitleCue, error) {
		if !strings.HasSuffix(tr.BaseURL, "/en?v=1&potc=1&c=WEB&pot=dmlk") { // of "vid"
			return nil, errors.New("empty")
		}
		return []yt.SubtitleCue{{Text: "Hello"}}, nil
	}
	svc.transSubFn = func(_ context.Context, cues []yt.SubtitleCue, _ string) ([]yt.SubtitleCue, error) {
		return []yt.SubtitleCue{{Text: cues[0].Text, Translated: "你好"}}, nil
	}
	yp := ytOpenAndWait(t, a, tt, "vid")
	yp.subtitles = []yt.SubtitleTrack{{Lang: "en", BaseURL: "https://example.test/en?v=1"}, {Lang: "de", BaseURL: "https://example.test/de?v=1"}}
	a.ytSelectSubtitle(yp, 0)
	waitYTPost(t, a, tt, func() bool { return len(yp.subCues) == 1 && yp.subCues[0].Translated == "你好" })
	a.ytSelectSubtitle(yp, 1)
	waitYTPost(t, a, tt, func() bool { return !yp.subLoading })
	if yp.activeSubIdx != -1 || !tt.HasText("字幕加载失败：empty") {
		t.Errorf("a track that did not load: active %d; %q", yp.activeSubIdx, tt.Texts())
	}
}
