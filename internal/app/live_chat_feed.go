package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	livepkg "douyin/internal/live"
)

// liveChatFeed is one broadcast's chat as it comes in: the lines of the side
// panel and the same lines flying over the picture. A MyLive cell has one, and
// so has a broadcast playing in MyYouTube.
type liveChatFeed struct {
	startedAt   time.Time // what the bullets' times count from
	dm          dmField
	bullets     []dmBullet
	sc          livepkg.SuperChatStore
	msgSeq      uint64
	messages    []liveChatItem
	chatList    ui.ListState
	wsCancel    context.CancelFunc
	wsGen       int
	wsOnline    bool
	wsStatusTxt string
}

func (f *liveChatFeed) stopDanmaku() {
	f.wsGen++
	if f.wsCancel != nil {
		f.wsCancel()
		f.wsCancel = nil
	}
	f.wsOnline = false
	f.wsStatusTxt = ""
}

func (f *liveChatFeed) clearBullets() {
	f.dm = dmField{}
	f.bullets = nil
}

// connectLiveChat has f follow the chat of rid on plat through connect until
// it is stopped or connected again. deliver runs on the UI thread.
func (a *app) connectLiveChat(f *liveChatFeed, plat livepkg.Platform, rid string,
	connect func(context.Context, func(livepkg.DanmakuMsg)) error, deliver func(livepkg.DanmakuMsg)) {
	f.stopDanmaku()
	ctx, cancel := context.WithCancel(context.Background())
	f.wsCancel = cancel
	gen := f.wsGen
	f.wsStatusTxt = "连接中…"
	post := func(fn func()) {
		a.post(func() {
			if f.wsGen == gen {
				fn()
			}
		})
	}
	statusCtx := livepkg.WithDanmakuStatus(ctx, func(online bool, err error) {
		if err != nil && ctx.Err() == nil && plat != livepkg.PlatformYouTube {
			log.Printf("live: danmaku %s:%s disconnected: %v", plat, rid, err)
		}
		post(func() {
			f.wsOnline = online
			if online {
				f.wsStatusTxt = "弹幕已连接"
			} else if plat == livepkg.PlatformYouTube && errors.Is(err, livepkg.ErrChatUnavailable) {
				f.wsStatusTxt = "此直播未开放聊天"
			} else if err != nil {
				f.wsStatusTxt = "弹幕重连中…"
			}
		})
	})
	go func() {
		err := connect(statusCtx, func(msg livepkg.DanmakuMsg) {
			post(func() {
				if !f.wsOnline {
					f.wsOnline = true
					f.wsStatusTxt = "弹幕已连接"
				}
				deliver(msg)
			})
		})
		if err != nil && ctx.Err() == nil && plat != livepkg.PlatformYouTube {
			log.Printf("live: danmaku %s:%s failed: %v", plat, rid, err)
		}
		post(func() {
			f.wsOnline = false
			if plat == livepkg.PlatformYouTube {
				f.wsStatusTxt = "YouTube 聊天暂不可用"
				if errors.Is(err, livepkg.ErrChatUnavailable) {
					f.wsStatusTxt = "此直播未开放聊天"
				}
			} else if err != nil {
				f.wsStatusTxt = "弹幕未连接"
			} else {
				f.wsStatusTxt = ""
			}
		})
	}()
}

// deliverLiveChat adds msg to f's lines and, with fly, sends it over the
// picture.
func (a *app) deliverLiveChat(f *liveChatFeed, plat livepkg.Platform, msg livepkg.DanmakuMsg, fly bool) {
	if msg.SuperChatDelete {
		f.sc.Delete(msg.ID)
		return
	}
	txt := strings.TrimSpace(msg.Text)
	if txt == "" {
		return
	}
	if msg.SuperChat {
		added := f.sc.Upsert(msg, a.clockNow())
		if msg.SuperChatBackfill || !added {
			return
		}
	}
	f.msgSeq++
	kind := liveChatMessage
	badge := livePlatformLabel(plat)
	priceCNY := livepkg.NormalizeSuperChatPrice(msg.PriceCNY)
	if priceCNY <= 0 && msg.Price > 0 {
		priceCNY = float64(msg.Price)
	}
	if msg.SuperChat {
		kind = liveChatSuperChat
		badge = "[SC]"
		if priceCNY > 0 {
			badge = fmt.Sprintf("[SC %s]", livepkg.FormatSuperChatPrice(priceCNY))
		}
		// The Douyu and Bilibili adapters already prepend this tag.
		txt = strings.TrimSpace(strings.TrimPrefix(txt, badge))
		txt = strings.TrimSpace(strings.TrimPrefix(txt, "[SC]"))
	}
	color := livePlatformColor(plat)
	f.messages = append(f.messages, liveChatItem{
		Key:        f.msgSeq,
		Kind:       kind,
		User:       msg.User,
		Badge:      badge,
		BadgeColor: uint32(color.R)<<16 | uint32(color.G)<<8 | uint32(color.B),
		Text:       txt,
		Color:      msg.Color,
		Price:      priceCNY,
	})
	if len(f.messages) > liveMaxCellMessages {
		f.messages = f.messages[len(f.messages)-liveMaxCellMessages:]
	}
	if !fly {
		return
	}
	if f.startedAt.IsZero() {
		f.startedAt = a.clockNow()
	}
	at := max(0, a.clockNow().Sub(f.startedAt))
	mode := msg.Mode
	if mode == 0 {
		mode = dmModeScroll
	}

	b := dmBullet{
		At:    at,
		Text:  txt,
		Color: msg.Color,
		Mode:  mode,
		Seq:   f.msgSeq,
	}
	if msg.SuperChat {
		if user := strings.TrimSpace(msg.User); user != "" {
			b.Text = user + "：" + b.Text
		}
		b.Text = badge + " " + b.Text
		if normalizeDanmakuColor(b.Color) == 0 {
			b.Color = 0xffd43b
		}
	}
	f.bullets = append(f.bullets, b)
	if drop := len(f.bullets) - liveMaxCellMessages; drop > 0 {
		for _, old := range f.bullets[:drop] {
			f.dm.drop(old)
		}
		f.bullets = slices.Delete(f.bullets, 0, drop)
		flightDur := f.dm.flight
		if flightDur <= 0 {
			flightDur = a.dmVideoFlight()
		}
		f.dm.prune(at, flightDur)
	}
}

func (a *app) liveChatFly(f *liveChatFeed, w, h float32, late time.Duration, pt dmPointer) ([]dmFlying, time.Duration) {
	if f.startedAt.IsZero() {
		return nil, -1
	}
	t := max(0, a.clockNow().Sub(f.startedAt)-late)
	return flyDanmakuBullets(a, &f.dm, f.bullets, t, w, h, pt)
}
