package app

import (
	"context"
	"testing"

	"douyin/internal/dy"
	livepkg "douyin/internal/live"
	"douyin/internal/live/pandatv"
	"douyin/internal/media"
)

func TestMyLivePandaTVRoom(t *testing.T) {
	t.Parallel()
	env := newMyLiveTestEnv(t)
	const hls = "https://x.playback.live-video.net/high.m3u8"
	env.backend.plans["pandatv:heaveninc"] = livepkg.StreamPlan{
		Platform: livepkg.PlatformPandaTV, RoomID: "heaveninc", Anchor: "헤븐", Title: "헤븐 시즌5",
		State: livepkg.StateLive, HlsURL: hls,
		Qualities: []livepkg.Quality{{ID: "chunked", Label: "1080p60", Active: true}, {ID: "720p30", Label: "720p"}},
	}
	env.a.switchMode(modeLive)
	env.a.ml.rawInput = "https://www.pandalive.co.kr/play/heaveninc"
	env.a.liveSubmitInput()
	env.settle()
	cell := env.a.ml.cells[0]
	if cell.platform != livepkg.PlatformPandaTV || cell.roomID != "heaveninc" {
		t.Fatalf("pasted link opened %s:%s", cell.platform, cell.roomID)
	}
	if p := env.lastPlayer(); p == nil || p.url != hls || cell.activeProto != "HLS" {
		t.Fatalf("player %+v proto %q", p, cell.activeProto)
	}
	if ch, ok := env.a.ml.isChannelSubscribed(livepkg.PlatformPandaTV, "heaveninc"); !ok || ch.URL != "https://www.pandalive.co.kr/play/heaveninc" {
		t.Fatalf("subscription %+v %v", ch, ok)
	}
	// The room's chat as the real client answers it.
	env.a.connectLiveChat(&cell.liveChatFeed, cell.platform, cell.roomID, func(ctx context.Context, onMsg func(livepkg.DanmakuMsg)) error {
		return pandatv.NewClient(nil).ConnectDanmaku(ctx, cell.roomID, onMsg)
	}, func(livepkg.DanmakuMsg) {})
	env.a.ml.chatOpen = true
	env.settle()
	if !env.tt.HasText(livePandaTVNoChat) || !env.tt.HasText("PandaTV") || env.tt.HasText("去登录") || env.tt.HasText("弹幕已连接") {
		t.Fatalf("PandaTV chat hint or filter: %v", env.tt.Texts())
	}
	shotTo(t, env.tt, "pandatv-room")
}

func TestMyLivePandaTVRefusalIsShown(t *testing.T) {
	t.Parallel()
	env := newMyLiveTestEnv(t)
	env.a.openLiveStream = func(context.Context, string, media.StreamOptions, bool) (players, error) {
		return players{}, pandatv.ErrIPBlocked
	}
	env.a.switchMode(modeLive)
	env.a.ml.rawInput = "pandatv:heaveninc"
	env.a.liveSubmitInput()
	env.settle()
	if !env.tt.HasText(pandatv.ErrIPBlocked.Error()) {
		t.Fatalf("refusal not shown: %v", env.tt.Texts())
	}
	shotTo(t, env.tt, "pandatv-blocked")
}

func TestMyLivePandaTVHot(t *testing.T) {
	t.Parallel()
	env := newMyLiveTestEnv(t)
	env.backend.hotFn = func(p livepkg.Platform) dy.Pager[livepkg.SearchRoom] {
		done := false
		return func() ([]livepkg.SearchRoom, error) {
			if done || p != livepkg.PlatformPandaTV {
				return nil, nil
			}
			done = true
			return []livepkg.SearchRoom{{Platform: p, RoomID: "heaveninc", Title: "헤븐 시즌5 8화", Anchor: "헤븐", Category: "音乐", Online: 594, State: livepkg.StateLive}}, nil
		}
	}
	env.a.switchMode(modeLive)
	env.settle()
	for _, label := range []string{"逛逛热门直播", "PandaTV"} {
		if err := env.tt.Click(label); err != nil {
			t.Fatalf("%s: %v in %q", label, err, env.tt.Texts())
		}
		env.settle()
	}
	if !env.tt.HasText("헤븐 시즌5 8화") {
		t.Fatalf("PandaTV hot rooms missing: %q", env.tt.Texts())
	}
	shotTo(t, env.tt, "pandatv-hot")
}
