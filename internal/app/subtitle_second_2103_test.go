package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"douyin/internal/dy"
	"douyin/internal/media"
	"douyin/internal/plugin"
	"douyin/internal/tvbox"
	"douyin/internal/yt"
)

// writeTwoSRT writes a Chinese and an English sidecar beside a video: both
// speak in its first 10 seconds, the Chinese one alone until 20.
func writeTwoSRT(t *testing.T) string {
	t.Helper()
	video := filepath.Join(t.TempDir(), "movie.mp4")
	for name, data := range map[string]string{
		"movie.mp4":    "x",
		"movie.zh.srt": "1\n00:00:00,000 --> 00:00:10,000\n你好世界\n\n2\n00:00:10,000 --> 00:00:20,000\n只有中文\n",
		"movie.en.srt": "1\n00:00:00,000 --> 00:00:10,000\nHello world\n",
	} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(video), name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return video
}

// secondSubPicked turns the track name on as 副字幕 in the open menu, finds
// both lines on the picture in order, and turns it off again.
func secondSubPicked(t *testing.T, a *app, tt *ui.Tester, menu *bool, name, chosen, second string) {
	t.Helper()
	*menu = true
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%v; texts=%q", err, tt.Texts())
		}
		tt.Frame()
	}
	click("副字幕：" + name)
	waitUntil(t, a, tt, "both lines", func() bool { return tt.HasText(chosen) && tt.HasText(second) })
	tt.Advance(500 * time.Millisecond) // the menu has come in
	saveShot(t, tt, "2103-"+t.Name()[strings.LastIndex(t.Name(), "/")+1:])
	above := func() bool {
		up, ok1 := tt.Find(chosen)
		down, ok2 := tt.Find(second)
		return ok1 && ok2 && up.Y+up.H <= down.Y
	}
	if !above() {
		t.Fatal("the 副字幕 is not under the chosen one")
	}
	click("副字幕在上")
	if above() {
		t.Fatal("副字幕在上 left it under")
	}
	click("副字幕在上")
	click("副字幕：" + name)
	if tt.HasText(second) || !tt.HasText(chosen) {
		t.Fatalf("turned off: %q", tt.Texts())
	}
	click("副字幕：" + name)
	waitUntil(t, a, tt, "both lines again", func() bool { return tt.HasText(second) })
}

// #2103: every desktop player shows a second subtitle track with the chosen one.
func TestSecondSubtitleTrack(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		s := &slot{v: dy.Video{ID: localIDPrefix + writeTwoSRT(t), Desc: "movie", Duration: time.Minute}, resume: 2 * time.Second}
		a := withRoots(&app{pages: []*page{{title: "本地", list: []*slot{s}, done: true}}, posted: make(chan func(), 16)})
		tt := newTester(a)
		waitUntil(t, a, tt, "the English sidecar", func() bool { return tt.HasText("Hello world") })
		secondSubPicked(t, a, tt, &a.subtitleOpen, "zh", "Hello world", "你好世界")
		s.resume = 12 * time.Second
		tt.Frame()
		if !tt.HasText("只有中文") || tt.HasText("Hello world") {
			t.Fatalf("each track has its own time: %q", tt.Texts())
		}
		// Chosen in its turn, the second is no longer second.
		a.subtitleOpen = true
		tt.Frame()
		if err := tt.Click("zh"); err != nil {
			t.Fatal(err)
		}
		if s.subSecond != nil || s.subTrack != 0 {
			t.Fatalf("second %v, chosen %d", s.subSecond, s.subTrack)
		}
	})

	t.Run("bili", func(t *testing.T) { // a downloaded video's files
		video := writeTwoSRT(t)
		a, tt, _ := newBiliTestApp(t, &stubBiliService{})
		a.openBiliStream = func(context.Context, string, media.StreamOptions, bool) (players, error) {
			return players{vp: &fakeHGVideoPlayer{dur: time.Minute, pos: 2 * time.Second, volume: 1, speed: 1}}, nil
		}
		a.switchMode(modeBili)
		tt.SetSize(1600, 1000) // room for 字幕 on the bar
		a.biliPlayLocalFile(video, "双字幕", "", "")
		waitUntil(t, a, tt, "the Chinese file", func() bool { return a.bili.player.pl.vp != nil && tt.HasText("你好世界") })
		secondSubPicked(t, a, tt, &a.bili.player.subtitleOpen, "en", "你好世界", "Hello world")
	})

	t.Run("youtube", func(t *testing.T) {
		svc := &stubYTService{
			watchFn: func(_ context.Context, id string) (*yt.WatchSession, error) {
				return &yt.WatchSession{
					VideoID: id, ServerABRURL: "https://rr1.googlevideo.com/videoplayback?n=x", UstreamerConfig: []byte("cfg"),
					Formats: []yt.Format{
						{Itag: 137, MimeType: "video/mp4", Codecs: "avc1.640028", Height: 1080, Width: 1920, FPS: 30, Bitrate: 2500000, IsVideo: true},
						{Itag: 140, MimeType: "audio/mp4", Codecs: "mp4a.40.2", Bitrate: 128000, AudioChannels: 2, IsAudio: true},
					},
					Subtitles: []yt.SubtitleTrack{{Lang: "zh-Hans", Name: "中文", BaseURL: "https://yt/zh"}, {Lang: "ja", Name: "日本語", BaseURL: "https://yt/ja"}},
					Detail:    yt.VideoDetail{Video: yt.Video{ID: id, Title: "双字幕", DurationSec: 300}},
				}, nil
			},
			fetchSubFn: func(_ context.Context, tr yt.SubtitleTrack) ([]yt.SubtitleCue, error) {
				return []yt.SubtitleCue{{End: time.Minute, Text: map[string]string{"zh-Hans": "你好世界", "ja": "こんにちは"}[tr.Lang]}}, nil
			},
		}
		a := withRoots(&app{
			pages: []*page{stub("推荐", 1)}, posted: make(chan func(), 128), volume: 1,
			settingsFile: filepath.Join(t.TempDir(), "settings.json"),
			newYTService: func(yt.Config) yt.Service { return svc },
			prepareYTSABR: func(_ context.Context, _ yt.Service, ws *yt.WatchSession) (string, []byte, error) {
				return ws.ServerABRURL, []byte("token"), nil
			},
			openYTStream: func(context.Context, string, media.StreamOptions, bool) (players, error) {
				return players{vp: &fakeHGVideoPlayer{dur: 5 * time.Minute, volume: 1, speed: 1}}, nil
			},
		})
		tt := newTester(a)
		t.Cleanup(a.ytClose)
		a.switchMode(modeYouTube)
		tt.Frame()
		a.ytSearch("https://youtu.be/M7lc1UVf-VE")
		waitUntil(t, a, tt, "the picked track", func() bool { return a.yt.player != nil && a.yt.player.activeSubIdx >= 0 && !a.yt.player.subLoading })
		a.ytSelectSubtitle(a.yt.player, 0)
		waitUntil(t, a, tt, "Chinese", func() bool { return tt.HasText("你好世界") })
		secondSubPicked(t, a, tt, &a.yt.player.subtitleOpen, "日本語", "你好世界", "こんにちは")
	})

	embedded := func(rawURL string) *fakeMKVPlayer {
		return &fakeMKVPlayer{
			fakeHGVideoPlayer: &fakeHGVideoPlayer{url: rawURL, dur: time.Minute, pos: 2 * time.Second, volume: 1, speed: 1},
			subTracks: []media.SubtitleTrack{
				{TrackNum: 4, Codec: "S_TEXT/UTF8", Language: "chi", Label: "简中", Default: true},
				{TrackNum: 5, Codec: "S_TEXT/UTF8", Language: "eng", Label: "English"},
				{TrackNum: 6, Codec: "S_HDMV/PGS", Language: "eng", Label: "PGS"},
			},
			cues: map[uint64][]media.SubtitleCue{4: {{End: time.Minute, Text: "你好世界"}}, 5: {{End: time.Minute, Text: "Hello world"}}},
		}
	}

	t.Run("plugin", func(t *testing.T) { // a server's file under a container's track
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("1\n00:00:00,000 --> 00:00:30,000\nBonjour\n"))
		}))
		defer srv.Close()
		env := newPluginTestEnv(t)
		env.a.openPluginStream = func(_ context.Context, rawURL string, _ media.StreamOptions, _ bool) (players, error) {
			return players{vp: embedded(rawURL)}, nil
		}
		fake := newFakeEmbyDesktopPlugin()
		fake.configured = true
		fake.episodes = []plugin.EpisodeItem{{ID: "1", Number: 1, Title: "一", Token: "1"}}
		fake.stream = plugin.ResolvedStream{StreamURL: "http://emby.local/stream.mkv", URLKind: "mkv",
			Subtitles: []plugin.SubtitleTrack{{ID: "fr", Label: "Français", Lang: "fr", Format: "srt", URL: srv.URL + "/fr.srt"}}}
		registerFakeEmbyDesktop(env.a, fake)
		env.a.switchMode(pluginMode("emby_test"))
		p := env.a.activePlugin()
		env.a.pluginOpenCardFor(p, plugin.CatalogCard{ID: "work", Title: "双字幕", ContentKind: "movie"})
		env.wait(t, "the stream", func() bool { return p.player != nil && len(p.player.mkvSubTracks) == 3 })
		env.a.pluginSelectEmbeddedSubtitle(p.player, 4)
		secondSubPicked(t, env.a, env.tt, &p.player.subtitleOpen, "Français", "你好世界", "Bonjour")
		secondSubPicked(t, env.a, env.tt, &p.player.subtitleOpen, "English", "你好世界", "Hello world")
		if _, ok := env.tt.Find("副字幕：PGS"); ok {
			t.Fatal("a picture track has no text to put under another")
		}
	})

	t.Run("tv", func(t *testing.T) {
		a, tt, _ := newTVTestApp(t, &fakeTVService{
			cfg: &tvbox.LoadedConfig{SourceURL: "http://sub.test/cfg.json", Sites: []tvbox.Site{{Key: "pan", Name: "网盘", Type: tvbox.SiteCMSJSON, API: "http://pan.test/api"}}},
			detail: &tvbox.VodDetail{Vod: tvbox.Vod{SiteKey: "pan", ID: "1", Title: "双字幕"},
				Routes: []tvbox.PlayRoute{{Flag: "原盘", Episodes: []tvbox.Episode{{Name: "正片", URL: "ep"}}}}},
			play: &tvbox.PlayResult{URL: "http://cdn.test/movie.mkv"},
		})
		a.openTVStream = func(_ context.Context, rawURL string, _ media.StreamOptions, _, _ bool) (players, error) {
			return players{vp: embedded(rawURL)}, nil
		}
		a.switchMode(modeTVBox)
		a.tvAddSubscription("", "http://sub.test/cfg.json")
		waitTV(t, a, tt, "config", func() bool { return a.tv != nil && a.tv.loaded != nil })
		a.tvOpenVod(tvbox.Vod{SiteKey: "pan", ID: "1", Title: "双字幕"})
		waitTV(t, a, tt, "the stream", func() bool { return a.tv.player != nil && a.tv.player.embedSubNum == 4 && !a.tv.player.loading })
		secondSubPicked(t, a, tt, &a.tv.player.subMenuOpen, "English", "你好世界", "Hello world")
	})
}
