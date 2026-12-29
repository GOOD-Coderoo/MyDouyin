package app

import (
	"context"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"douyin/internal/yt"
)

// PureWeb browser-cookie login: either Google sign-in in an in-app page (cookies
// harvested once the page lands back on youtube.com) or a pasted Cookie header /
// Cookie-Editor JSON export. Cookies are verified by yt.Client against WEB and
// persisted via securestore; playback and browsing then run on WEB/MWEB, not TV.

type ytWebCookieSetter interface {
	SetWebCookie(context.Context, string) (yt.Account, error)
}

func ytCookiePairsHeader(cs []mygo.Cookie) string {
	parts := make([]string, 0, len(cs))
	for _, k := range cs {
		if k.Name != "" {
			parts = append(parts, k.Name+"="+k.Value)
		}
	}
	return strings.Join(parts, "; ")
}

func ytHasLoginCookie(cs []mygo.Cookie) bool {
	return slices.ContainsFunc(cs, func(k mygo.Cookie) bool {
		return k.Name == "SAPISID" || k.Name == "__Secure-3PAPISID" || k.Name == "__Secure-3PSID"
	})
}

func (a *app) ytOpenWebAccountLogin() {
	y := a.ensureYT()
	if y == nil || y.svc == nil || a.win == nil {
		return
	}
	if !mygo.WebViewAvailable() {
		y.loginOpen = true
		y.webPasteOpen = true
		y.webLoginErr = "当前系统不支持内嵌网页登录，请改用下方「粘贴 Cookie 登录」"
		return
	}
	a.ytCloseLogin()
	y.accountOpen = false
	y.webLoginErr = ""
	y.webLoginBusy = false

	pageOpts, err := a.hostApp().overseas.pageOptions()
	if err != nil {
		y.loginOpen = true
		y.webLoginErr = "验证页打不开：" + err.Error()
		return
	}
	pageOpts = ytVerifyPageOptions(pageOpts, runtime.GOOS)
	v, err := newWebView(a.win, mygo.WebViewOptions{
		URL:  "https://accounts.google.com/ServiceLogin?service=youtube&hl=zh-CN&continue=" + url.QueryEscape("https://www.youtube.com/"),
		Page: pageOpts,
	})
	if err != nil {
		y.loginOpen = true
		y.webLoginErr = "验证页打不开：" + err.Error()
		return
	}
	v.Page().SetAudioMuted(true)
	y.webLoginView = v

	go func() {
		deadline := time.Now().Add(5 * time.Minute)
		triedHeader := ""
		for time.Now().Before(deadline) {
			time.Sleep(1200 * time.Millisecond)
			var open bool
			var at string
			a.call(func() {
				open = a.yt == y && y.webLoginView == v
				if open {
					at = v.Page().URL()
				}
			})
			if !open {
				return
			}
			if !strings.HasPrefix(at, "https://www.youtube.com/") {
				continue
			}
			var (
				cs      []mygo.Cookie
				srcSess = pageOpts.Session
			)
			if srcSess != nil {
				cs, _ = overseasCookies(srcSess, "youtube.com")
			}
			if !ytHasLoginCookie(cs) {
				defSess := mygo.DefaultSession()
				if defCS, err := overseasCookies(defSess, "youtube.com"); err == nil && ytHasLoginCookie(defCS) {
					cs, srcSess = defCS, defSess
				}
			}
			if !ytHasLoginCookie(cs) {
				continue
			}
			rawHeader := ytCookiePairsHeader(cs)
			if rawHeader == triedHeader {
				continue
			}
			triedHeader = rawHeader

			setter, ok := y.svc.(ytWebCookieSetter)
			if !ok {
				a.post(func() {
					if a.yt != y || y.webLoginView != v {
						return
					}
					a.ytCloseWebLoginView()
					y.loginOpen = true
					y.webLoginErr = "当前 YouTube 服务不支持网页 Cookie 登录"
				})
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			acc, serr := setter.SetWebCookie(ctx, rawHeader)
			cancel()
			if serr == nil && srcSess != nil {
				_ = copyWebCookies(srcSess, mygo.DefaultSession(), "youtube.com")
			}
			a.post(func() {
				if a.yt != y || y.webLoginView != v {
					return
				}
				if serr != nil {
					// Keep the page open so the user can finish signing in or fix cookies.
					y.webLoginErr = serr.Error()
					return
				}
				a.finishYTWebLogin(y, acc)
			})
		}
	}()
}

func (a *app) submitYTWebCookie(raw string) {
	y := a.yt
	if y == nil || y.svc == nil || y.webLoginBusy {
		return
	}
	if strings.TrimSpace(raw) == "" {
		y.webLoginErr = "请先粘贴 Cookie 内容"
		return
	}
	setter, ok := y.svc.(ytWebCookieSetter)
	if !ok {
		y.webLoginErr = "当前 YouTube 服务不支持网页 Cookie 登录"
		return
	}
	y.webLoginBusy = true
	y.webLoginErr = ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		acc, err := setter.SetWebCookie(ctx, raw)
		cancel()
		a.post(func() {
			if a.yt != y {
				return
			}
			y.webLoginBusy = false
			if err != nil {
				y.webLoginErr = err.Error()
				return
			}
			a.finishYTWebLogin(y, acc)
		})
	}()
}

// finishYTWebLogin runs on the UI thread after SetWebCookie succeeded.
func (a *app) finishYTWebLogin(y *ytApp, acc yt.Account) {
	a.ytCloseWebLoginView()
	a.ytCloseLogin()
	y.webLoginBusy = false
	y.webLoginErr = ""
	y.webPasteDraft = ""
	y.webPasteOpen = false
	y.authChecked = true
	y.accountGen++
	a.ytSyncSession()
	// ytSyncSession reads HasSession()/CurrentAccount() from the verified web cookie.
	if !y.signedIn {
		y.signedIn = true
		y.account = acc
	}
	if y.root == ytRootSubs {
		a.ytLoadSubs(true)
	} else if y.root == ytRootMine {
		a.ytLoadMine(y.mineTab, true)
	}
	a.toast = "YouTube 网页登录成功：" + ytFirstNonEmpty(acc.Name, "已就绪")
}

func (a *app) ytCloseWebLoginView() {
	if y := a.yt; y != nil && y.webLoginView != nil {
		y.webLoginView.Destroy()
		y.webLoginView = nil
	}
}

func (a *app) ytWebLoginViewDialog(c *ui.Context) {
	y := a.yt
	if (a.mode != modeYouTube && a.mode != modeLive) || y == nil || y.webLoginView == nil {
		return
	}
	open := true
	ui.DialogBase(c.Key("yt-web-login-dlg"), &open, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.55))
		w, h := c.Size()
		panel.Width(min(560, w-48)).Height(min(720, h-48)).Radius(16).Clip().
			Background(pal.popover).Border(1, pal.popoverBd).
			Shadow(0, 10, 30, -6, pal.cardShadow).Label(tl("Google 网页登录"))
		ui.Row(c).Height(52).PaddingX(18).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, tl("登录 YouTube 网页版账号")).FontSize(14).FontWeight(boldWeight(600)).TextColor(pal.strong).Grow(1)
			if ui.Button(c.Key("yt-web-login-close"), tl("取消")).Clicked() {
				open = false
			}
		})
		if y.webLoginErr != "" {
			ui.Box(c).Padding(6, 18).Children(func() {
				ui.Text(c, tl(y.webLoginErr)).FontSize(12).TextColor(youtubeAccent).MaxLines(2)
			})
		}
		ui.WebView(c, y.webLoginView).Grow(1)
	})
	if !open {
		a.ytCloseWebLoginView()
	}
}
