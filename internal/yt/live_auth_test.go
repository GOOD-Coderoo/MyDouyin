package yt

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type liveAuthTransport func(*http.Request) (*http.Response, error)

func (fn liveAuthTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func liveAuthResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

const liveLoginPage = `<script>var ytInitialPlayerResponse = {"playabilityStatus":{"status":"LOGIN_REQUIRED","reason":"Sign in to confirm"}};</script>`
const liveAccountPlayerJSON = `{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"live0000001","title":"Live","channelId":"UC1234567890123456789012","isLive":true},"streamingData":{"hlsManifestUrl":"https://manifest.googlevideo.com/live/index.m3u8"}}`

func liveOAuthClient(tr liveAuthTransport) *Client {
	c := New(Config{HTTPClient: &http.Client{Transport: tr}})
	c.session.OAuth = &oauthToken{AccessToken: "fake-live-access", RefreshToken: "fake-live-refresh", ExpiresAt: time.Now().Add(time.Hour)}
	return c
}

func TestLiveSessionRequestsDoNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		calls := 0
		c := liveOAuthClient(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.Path == "/redirected" {
				t.Fatal("session request followed redirect")
			}
			res := liveAuthResponse(status, "")
			res.Header.Set("Location", "/redirected")
			return res, nil
		})
		if _, err := c.ensureAccessToken(t.Context(), true); err == nil {
			t.Fatal("accepted redirected refresh")
		}
		if _, err := c.fetchPageAs(t.Context(), "/watch", "test=1"); err == nil {
			t.Fatal("accepted redirected signed-in page")
		}
		if _, err := c.liveChatPoll(t.Context(), liveChatSession{cookie: "test=1"}, "page"); err == nil || calls != 3 {
			t.Fatalf("status %d: calls=%d err=%v", status, calls, err)
		}
	}
}

// A broadcast the page refuses plays as MyYouTube plays it, on MWEB with the
// web sign-in; the TV login is never used.
func TestLiveWatchWebSignIn(t *testing.T) {
	const members = `<script>var ytInitialPlayerResponse = {"playabilityStatus":{"status":"UNPLAYABLE","reason":"Members only"}};</script>`
	for _, tc := range []struct {
		name, page, cookie string
		live               bool
	}{
		{"login required", liveLoginPage, pureWebCookie, true},
		{"members only", members, pureWebCookie, true},
		{"incomplete page", "<html>shell</html>", pureWebCookie, true},
		{"page plays too", `<script>var ytInitialPlayerResponse = ` + liveAccountPlayerJSON + `;</script>`, pureWebCookie, true}, // #2047
		{"signed out", liveLoginPage, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := liveOAuthClient(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer") {
					t.Error("the TV login was used")
				}
				switch {
				case r.URL.Path == "/watch":
					return liveAuthResponse(200, tc.page), nil
				case r.URL.Path == "/youtubei/v1/player" && r.Header.Get("Cookie") == pureWebCookie && strings.Contains(r.Header.Get("Authorization"), "SAPISIDHASH"):
					return liveAuthResponse(200, liveAccountPlayerJSON), nil
				case r.URL.Path == "/youtubei/v1/player":
					return liveAuthResponse(200, `{"playabilityStatus":{"status":"LOGIN_REQUIRED"}}`), nil
				}
				return liveAuthResponse(404, ""), nil
			})
			c.cfg.PureWeb, c.webCookieSaved = true, tc.cookie
			sess, err := c.LiveWatch(t.Context(), "live0000001")
			if err != nil || sess.IsLive != tc.live || sess.NeedSignIn == tc.live || (sess.HLSManifestURL != "") != tc.live {
				t.Fatalf("session=%+v err=%v", sess, err)
			}
			if tc.live && sess.SABRClient() != 2 {
				t.Fatalf("plays as client %d, not as Watch does", sess.SABRClient())
			}
		})
	}
}
