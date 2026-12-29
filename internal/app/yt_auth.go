package app

import (
	"log"
	"net/url"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// openExternalBrowser opens rawURL in the user's default browser. On macOS it
// invokes /usr/bin/open so LaunchServices launch errors (such as a disabled
// default Safari in a sandboxed session) are detected and automatically fall
// back to installed Chromium/Firefox browsers instead of failing silently.
func openExternalBrowser(rawURL string) error {
	if runtime.GOOS != "darwin" {
		return mygo.Shell.OpenExternal(rawURL)
	}
	if _, err := exec.Command("/usr/bin/open", rawURL).CombinedOutput(); err == nil {
		return nil
	}
	for _, appName := range []string{"Google Chrome", "Arc", "Microsoft Edge", "Brave Browser", "Firefox", "ego lite"} {
		if _, err := exec.Command("/usr/bin/open", "-a", appName, rawURL).CombinedOutput(); err == nil {
			return nil
		}
	}
	return mygo.Shell.OpenExternal(rawURL)
}

// ytOpenLogin opens the YouTube sign-in: Google's page in the app, or a
// pasted Cookie.
func (a *app) ytOpenLogin() {
	y := a.ensureYT()
	if y == nil || y.svc == nil {
		return
	}
	y.accountOpen = false
	y.loginOpen = true
}

func (a *app) ytCloseLogin() {
	if a.yt != nil {
		a.yt.loginOpen = false
	}
}

// ytLoginDialog offers the two web sign-ins of YouTube.
func (a *app) ytLoginDialog(c *ui.Context) {
	y := a.yt
	if (a.mode != modeYouTube && a.mode != modeLive) || y == nil || !y.loginOpen {
		return
	}
	open := y.loginOpen
	ui.DialogBase(c.Key("yt-login-dlg"), &open, func(back, card ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.56))
		card.Width(388).Padding(22, 24).Gap(14).Radius(18).
			AlignItems(ui.Center).Background(pal.popover).Border(1, pal.popoverBd).
			Shadow(0, 20, 48, -12, pal.cardShadow).Label(tl("登录 YouTube"))
		dlgTheme := *c.Theme()
		dlgTheme.Background = pal.popover
		ui.Themed(c, &dlgTheme).FillWidth().AlignItems(ui.Center).Gap(14).Background(ui.Transparent).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Grow(1).Children(func() {
					if youtubeLogo != nil {
						ui.Image(c, youtubeLogo).Size(24, 24).Radius(6).Fit(ui.Cover)
					}
					ui.Text(c, tl("登录 YouTube")).FontSize(15.5).FontWeight(boldWeight(700)).TextColor(pal.strong)
				})
				if iconButton(c.Key("yt-login-close"), iconClose, 16, pal.muted, "关闭").Clicked() {
					open = false
				}
			})

			ui.Text(c, tl("登录后自动同步个性化首页、频道订阅、观看历史、稍后观看与点赞互动")).
				FontSize(12).TextColor(pal.muted).TextAlign(ui.Center)

			web := ui.ButtonBase(c.Key("yt-web-login-google")).FillWidth().Height(40).Radius(20).
				Center().Gap(8).FocusRing(false).Label(tl("Google 网页登录"))
			web.Background(onOff(web.Hovered(), pal.accent.Alpha(0.88), pal.accent)).Children(func() {
				ui.Icon(c, iconGlobe).Size(15, 15).TextColor(white)
				ui.Text(c, tl("Google 网页登录")).FontSize(13.5).FontWeight(boldWeight(600)).TextColor(white)
			})
			if web.Clicked() {
				a.ytOpenWebAccountLogin()
			}
			if ui.Button(c.Key("yt-web-login-toggle-paste"), tl(onOff(y.webPasteOpen, "收起 Cookie 粘贴登录", "粘贴 Cookie 登录"))).FillWidth().Clicked() {
				y.webPasteOpen = !y.webPasteOpen
				y.webLoginErr = ""
			}
			if y.webPasteOpen {
				ui.Column(c).FillWidth().Gap(8).Children(func() {
					ui.Text(c, tl("在浏览器登录 youtube.com 后，复制 Cookie（含 SAPISID）或 Cookie-Editor JSON 粘贴到这里")).
						FontSize(11.5).LineHeight(1.4).TextColor(pal.muted)
					focused := c.Focused(y.webPasteBox)
					ui.Box(c.Key("yt-web-cookie-box")).FillWidth().MinHeight(80).Padding(8, 10).Radius(10).
						Background(onOff(focused, pal.searchFocus, pal.searchTint)).
						Border(1, onOff(focused, pal.focusBorder, pal.searchBorder)).Children(func() {
						ui.TextAreaBase(c.Key("yt-web-cookie-input"), &y.webPasteDraft).Bind(&y.webPasteBox).
							Grow(1).MinWidth(0).MaxHeight(120).FontSize(12).
							Placeholder(tl("SAPISID=...; __Secure-3PSID=...")).Label(tl("YouTube Cookie 输入框"))
					})
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						if ui.Button(c.Key("yt-web-cookie-clip"), tl("剪贴板粘贴")).Disabled(y.webLoginBusy).Clicked() {
							clip := strings.TrimSpace(mygo.Clipboard.ReadText())
							if clip != "" {
								y.webPasteDraft, y.webLoginErr = clip, ""
							}
						}
						ui.Box(c).Grow(1)
						if ui.Button(c.Key("yt-web-cookie-submit"), tl(onOff(y.webLoginBusy, "验证中…", "验证并登录"))).Disabled(y.webLoginBusy).Clicked() {
							a.submitYTWebCookie(y.webPasteDraft)
						}
					})
				})
			}

			if y.webLoginErr != "" {
				ui.Text(c, tl(y.webLoginErr)).FontSize(12).TextColor(youtubeAccent).MaxLines(3)
			}
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if ui.Button(c.Key("yt-auth-proxy"), tl("代理设置")).Clicked() {
					open = false
					a.openSettings(settingsNetwork)
				}
				if ui.Button(c.Key("yt-auth-cancel"), tl("取消")).Clicked() {
					open = false
				}
			})
		})
	})
	if !open {
		a.ytCloseLogin()
	}
}

func (a *app) ytAccountDialog(c *ui.Context) {
	y := a.yt
	if (a.mode != modeYouTube && a.mode != modeLive) || y == nil || !y.accountOpen {
		return
	}
	acc := y.account
	ui.DialogBase(c.Key("yt-acc-dlg"), &y.accountOpen, func(back, card ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.45))
		card.Width(320).Padding(20, 22).Gap(14).Radius(16).
			AlignItems(ui.Stretch).Background(pal.popover).Border(1, pal.popoverBd).
			Shadow(0, 18, 44, -10, pal.cardShadow).Label(tl("YouTube 账号"))
		dlgTheme := *c.Theme()
		dlgTheme.Background = pal.popover
		ui.Themed(c, &dlgTheme).FillWidth().AlignItems(ui.Stretch).Gap(14).Background(ui.Transparent).Children(func() {
			ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
				a.ytAvatar(c, y, acc.Avatar, acc.Name, 48)
				ui.Column(c).Gap(3).Grow(1).Shrink(1).MinWidth(0).Children(func() {
					ui.Text(c, tl(ytFirstNonEmpty(acc.Name, "YouTube 账号"))).FontSize(15.5).FontWeight(boldWeight(700)).TextColor(pal.strong).SingleLine()
					if acc.Handle != "" {
						ui.Text(c, tl(acc.Handle)).FontSize(12).TextColor(pal.muted).SingleLine()
					}
				})
				if iconButton(c.Key("yt-acc-close"), iconClose, 16, pal.muted, "关闭").Clicked() {
					y.accountOpen = false
				}
			})

			ui.Box(c).Height(1).Background(pal.hairline)

			ui.Row(c).Gap(8).Justify(ui.End).AlignItems(ui.Center).Children(func() {
				if ui.Button(c.Key("yt-acc-proxy"), tl("海外代理设置")).Clicked() {
					y.accountOpen = false
					a.openSettings(settingsNetwork)
				}
				if ui.Button(c.Key("yt-acc-logout"), tl(onOff(y.logoutBusy, "退出中…", "退出登录"))).Disabled(y.logoutBusy).Clicked() {
					a.ytLogout()
				}
			})
		})
	})
}

// ytWebSignIn is the Cookie header of the YouTube sign-in made in the verify
// page, "" without one.
func (a *app) ytWebSignIn() string {
	s, err := a.overseasCookieSession()
	if err != nil {
		return ""
	}
	cs, err := overseasCookies(s, "youtube.com")
	if err != nil || !slices.ContainsFunc(cs, func(k mygo.Cookie) bool {
		return k.Name == "SAPISID" || k.Name == "__Secure-3PSID"
	}) {
		return ""
	}
	parts := make([]string, len(cs))
	for i, k := range cs {
		parts[i] = k.Name + "=" + k.Value
	}
	return strings.Join(parts, "; ")
}

// ytVerifyFirefoxUA is the user agent of Google's sign-in in WebView2.
// Google refuses its sign-in in embedded Edge WebView2, whose own user
// agent and client hints name it (MicrosoftEdge/WebView2Feedback#1647):
// the page loads and takes the email, and 下一步 then goes nowhere (#956).
// An overridden user agent also drops WebView2's client hints. Firefox ESR
// 153's: Google also turns away browsers it finds out of date.
const ytVerifyFirefoxUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:153.0) Gecko/20100101 Firefox/153.0"

// ytVerifyPageOptions are the page options of Google's sign-in on goos.
// WKWebView already reads as Safari (safariUA), which Google accepts.
func ytVerifyPageOptions(opts mygo.PageOptions, goos string) mygo.PageOptions {
	if goos == "windows" {
		opts.UserAgent = ytVerifyFirefoxUA
	}
	return opts
}

// ytOpenVerify shows Google's sign-in for YouTube in a page over the app,
// and plays yp again once the page is back on YouTube signed in.
func (a *app) ytOpenVerify(yp *ytPlayer) {
	y := a.yt
	if y == nil || yp == nil || y.verify != nil || a.win == nil {
		return
	}
	watch := "https://www.youtube.com/watch?v=" + yp.video.ID
	pageOpts, err := a.hostApp().overseas.pageOptions()
	if err != nil {
		a.toast = "验证页打不开：" + err.Error()
		return
	}
	pageOpts = ytVerifyPageOptions(pageOpts, runtime.GOOS)
	v, err := newWebView(a.win, mygo.WebViewOptions{
		URL:  "https://accounts.google.com/ServiceLogin?service=youtube&hl=zh-CN&continue=" + url.QueryEscape(watch),
		Page: pageOpts,
	})
	if err != nil {
		a.toast = "验证页打不开：" + err.Error()
		return
	}
	v.Page().SetAudioMuted(true)
	y.verify = v
	go func() {
		for {
			time.Sleep(1500 * time.Millisecond)
			var open bool
			var at string
			a.call(func() {
				open = a.yt == y && y.verify == v
				if open {
					at = v.Page().URL()
				}
			})
			if !open {
				return
			}
			if !strings.HasPrefix(at, "https://www.youtube.com/") || a.ytWebSignIn() == "" {
				continue
			}
			a.post(func() {
				if a.yt != y || y.verify != v {
					return
				}
				if s := pageOpts.Session; s != nil {
					if err := copyWebCookies(s, mygo.DefaultSession(), "youtube.com"); err != nil {
						log.Printf("youtube: persist verification cookies: %v", err)
					}
				}
				a.ytCloseVerify()
				a.toast = "已登录 YouTube，正在重新载入"
				if y.player == yp {
					a.ytLoadWatchAndPlay(yp, yp.resume)
				}
			})
			return
		}
	}()
}

func (a *app) ytCloseVerify() {
	a.ytCloseWebLoginView()
	if y := a.yt; y != nil && y.verify != nil {
		y.verify.Destroy()
		y.verify = nil
	}
}

func (a *app) ytVerifyDialog(c *ui.Context) {
	y := a.yt
	if a.mode != modeYouTube || y == nil || y.verify == nil {
		return
	}
	open := true
	ui.DialogBase(c.Key("yt-verify-dlg"), &open, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.55))
		w, h := c.Size()
		panel.Width(min(560, w-48)).Height(min(720, h-48)).Radius(16).Clip().
			Background(pal.popover).Border(1, pal.popoverBd).
			Shadow(0, 10, 30, -6, pal.cardShadow).Label(tl("登录 YouTube 完成验证"))
		ui.Row(c).Height(52).PaddingX(18).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, tl("登录 YouTube 账号完成验证，登录后自动继续播放")).FontSize(14).FontWeight(boldWeight(600)).TextColor(pal.strong).Grow(1)
			if ui.Button(c.Key("yt-verify-close"), tl("以后再说")).Clicked() {
				open = false
			}
		})
		ui.WebView(c, y.verify).Grow(1)
	})
	if !open {
		a.ytCloseVerify()
	}
}
