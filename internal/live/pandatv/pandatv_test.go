package pandatv

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"douyin/internal/live"
	"douyin/internal/netproxy"
)

const onAirMedia = `{"code":"1_a","title":" 방송 ","userId":"tester","userNick":"테스터","category":"music","user":12,"isLive":true,"onAirType":"live","thumbUrl":"https://cdn.pandalive.co.kr/t.jpg","userImg":"https://cdn.pandalive.co.kr/u.png"}`

// site answers as PandaTV does. play is /live/play's status and body.
func site(t *testing.T, media string, playStatus int, play string, wantCookie ...string) *Client {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("POST /member/bj", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("userId") != "tester" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"result":false,"message":"유저 정보가 없습니다."}`)
			return
		}
		fmt.Fprintf(w, `{"result":true,"media":%s,"bjInfo":{"id":"tester","nick":"테스터","thumbUrl":"https://cdn.pandalive.co.kr/u.png"}}`, media)
	})
	mux.HandleFunc("POST /live/play", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("action") != "watch" || r.FormValue("userId") != "tester" {
			t.Errorf("play form = %v", r.Form)
		}
		if len(wantCookie) > 0 && r.Header.Get("Cookie") != wantCookie[0] {
			t.Error("direct play lost the account cookie")
		}
		w.WriteHeader(playStatus)
		fmt.Fprint(w, strings.ReplaceAll(play, "SRV", srv.URL))
	})
	mux.HandleFunc("POST /live", func(w http.ResponseWriter, r *http.Request) {
		if q := r.FormValue("searchVal"); q != "" && q != "테스터" && q != "yoru8654" && q != "0" {
			t.Errorf("searchVal = %q", q)
		}
		page := 1
		if r.FormValue("offset") != "0" {
			page = 2
		}
		rerun := strings.NewReplacer(`"tester"`, `"Rerun"`, `"onAirType":"live"`, `"onAirType":"rec"`).Replace(onAirMedia)
		fmt.Fprintf(w, `{"result":true,"list":[%s,%s],"page":{"page":%d,"lastPage":2}}`, onAirMedia, rerun, page)
	})
	mux.HandleFunc("POST /live/bj_list", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("searchVal") == "0" {
			fmt.Fprint(w, `{"result":false,"message":"검색어를 입력해 주세요."}`)
			return
		}
		adult := strings.NewReplacer(`"tester"`, `"Yoru8654"`, `"music"`, `"adt"`, `"isLive":true`, `"isLive":true,"isAdult":true`).Replace(onAirMedia)
		fmt.Fprintf(w, `{"result":true,"list":[
			{"userId":"resting","userNick":"휴방","thumbUrl":"https://cdn.pandalive.co.kr/r.png"},
			{"userId":"Yoru8654","userNick":"해솔","thumbUrl":"https://cdn.pandalive.co.kr/y.png","media":%s},
			{"userId":"tester","userNick":"테스터","thumbUrl":"https://cdn.pandalive.co.kr/u.png","media":%s}]}`, adult, onAirMedia)
	})
	mux.Handle("GET /master.m3u8", http.RedirectHandler("/cdn/master.m3u8", http.StatusFound))
	mux.HandleFunc("GET /cdn/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != originURL || r.Header.Get("Referer") != originURL+"/play/tester" {
			t.Errorf("playlist headers = %v", r.Header)
		}
		fmt.Fprint(w, "#EXTM3U\n"+
			`#EXT-X-MEDIA:TYPE=VIDEO,GROUP-ID="chunked",NAME="1080p60"`+"\n"+
			`#EXT-X-STREAM-INF:BANDWIDTH=8000000,RESOLUTION=1920x1080,VIDEO="chunked"`+"\nhigh.m3u8\n"+
			`#EXT-X-MEDIA:TYPE=VIDEO,GROUP-ID="720p30",NAME="720p"`+"\n"+
			`#EXT-X-STREAM-INF:BANDWIDTH=2400000,RESOLUTION=1280x720,VIDEO="720p30"`+"\nmid.m3u8\n")
	})
	mux.HandleFunc("GET /not-hls", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html>blocked</html>")
	})
	mux.HandleFunc("GET /single.m3u8", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("account cookie leaked to CDN")
		}
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:2.0,\nseg.ts\n")
	})
	c := NewClient(srv.Client())
	c.APIURL = srv.URL
	return c
}

func TestPandaTVAutoProxyBlock(t *testing.T) {
	c := site(t, onAirMedia, 200, `{"result":true,"PlayList":{"hls":[{"url":"SRV/single.m3u8"}]}}`, "sessKey=member")
	c.Cookies = func() string { return "sessKey=member" }
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/member/bj":
			fmt.Fprintf(w, `{"result":true,"media":%s,"bjInfo":{"id":"tester"}}`, onAirMedia)
		case "/live/play":
			if r.Header.Get("Cookie") != "sessKey=member" {
				t.Error("proxy play lost the account cookie")
			}
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"result":false,"errorData":{"code":"block"}}`)
		default:
			t.Errorf("HLS went through blocked proxy: %s", r.URL.Path)
			http.Error(w, "blocked", http.StatusForbidden)
		}
	}))
	defer proxy.Close()
	var resolver netproxy.Resolver
	netproxy.SetRuntimeSystemProxy(proxy.URL)
	defer netproxy.SetRuntimeSystemProxy("")
	c.hc = &http.Client{Transport: netproxy.NewTransport(resolver.Proxy)}
	c.AutoProxy = resolver.UsesAutoProxy
	req := live.StreamRequest{RoomID: "tester"}
	plan, err := c.ResolveStream(t.Context(), req)
	if err != nil || plan.MediaClient == nil || plan.MediaClient.Timeout != 0 {
		t.Fatalf("direct fallback: %v, client=%v", err, plan.MediaClient)
	}
	resp, err := plan.MediaClient.Get(plan.HlsURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HLS status %d", resp.StatusCode)
	}
	if err := resolver.Set(proxy.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ResolveStream(t.Context(), req); !errors.Is(err, ErrIPBlocked) {
		t.Fatalf("explicit proxy was bypassed: %v", err)
	}
}

func TestHotAndSearch(t *testing.T) {
	c := site(t, onAirMedia, 200, "")
	rooms, more, err := c.HotRooms(t.Context(), 1)
	if err != nil || !more || len(rooms) != 2 {
		t.Fatalf("hot = %+v, %v, %v", rooms, more, err)
	}
	want := live.SearchRoom{Platform: live.PlatformPandaTV, RoomID: "tester", Title: "방송", Anchor: "테스터", Category: "音乐",
		Cover: "https://cdn.pandalive.co.kr/t.jpg", Avatar: "https://cdn.pandalive.co.kr/u.png", Online: 12, State: live.StateLive}
	if rooms[0] != want || rooms[1].RoomID != "rerun" || rooms[1].State != live.StateReplay {
		t.Fatalf("rooms = %+v", rooms)
	}
	if _, more, err := c.HotRooms(t.Context(), 2); err != nil || more {
		t.Fatalf("last page: more=%v err=%v", more, err)
	}
}

// An adult room is only among the streamers, not the rooms, and a streamer
// off air is found too (#2014).
func TestSearchFindsStreamers(t *testing.T) {
	c := site(t, onAirMedia, 200, "")
	ids := func(keyword string, limit int) (out []string) {
		rooms, err := c.Search(t.Context(), keyword, limit)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rooms {
			out = append(out, r.RoomID+":"+string(r.State))
		}
		return out
	}
	for _, tc := range []struct {
		keyword string
		limit   int
		want    []string
	}{
		{"yoru8654", 10, []string{"yoru8654:live", "tester:live", "rerun:replay", "resting:offline"}},
		{" 테스터 ", 10, []string{"tester:live", "rerun:replay", "yoru8654:live", "resting:offline"}},
		{"yoru8654", 1, []string{"yoru8654:live"}},
		{"0", 10, []string{"tester:live", "rerun:replay"}}, // the streamers' list refuses it
	} {
		if got := ids(tc.keyword, tc.limit); !slices.Equal(got, tc.want) {
			t.Errorf("%q = %q, want %q", tc.keyword, got, tc.want)
		}
	}
	rooms, _ := c.Search(t.Context(), "yoru8654", 1)
	if r := rooms[0]; r.Anchor != "해솔" || r.Title != "방송" || r.Avatar != "https://cdn.pandalive.co.kr/y.png" || r.Online != 12 {
		t.Errorf("found %+v", r)
	}
}

func TestResolveStream(t *testing.T) {
	const multi = `{"result":true,"PlayList":{"hls":[{"url":"SRV/master.m3u8"}]}}`
	c := site(t, onAirMedia, 200, multi)
	for _, tc := range []struct {
		req    live.StreamRequest
		file   string
		active int
	}{
		{live.StreamRequest{RoomID: "Tester", AutoHighest: true}, "/cdn/high.m3u8", 0},
		{live.StreamRequest{RoomID: "tester", QualityID: "720p30"}, "/cdn/mid.m3u8", 1},
	} {
		plan, err := c.ResolveStream(t.Context(), tc.req)
		if err != nil || plan.State != live.StateLive || plan.HlsURL != c.APIURL+tc.file || len(plan.Qualities) != 2 || !plan.Qualities[tc.active].Active {
			t.Fatalf("%+v: plan = %+v, %v", tc.req, plan, err)
		}
	}
	c = site(t, onAirMedia, 200, `{"result":true,"PlayList":{"hls2":[{"url":"SRV/single.m3u8"}]}}`)
	if plan, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: "tester"}); err != nil || plan.HlsURL != c.APIURL+"/single.m3u8" {
		t.Fatalf("single quality: %+v, %v", plan, err)
	}
	c = site(t, onAirMedia, 200, `{"result":true,"PlayList":{"hls":[{"url":"SRV/not-hls"}]}}`)
	if _, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: "tester"}); !errors.Is(err, ErrNoHLS) {
		t.Fatalf("non-playlist response: %v", err)
	}
	c = site(t, "[]", 200, multi)
	if plan, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: "tester"}); err != nil || plan.State != live.StateOffline || plan.Anchor != "테스터" {
		t.Fatalf("offline: %+v, %v", plan, err)
	}
	if _, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: "nobody"}); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("missing room: %v", err)
	}
}

// A refused room says why in Chinese, keeps its title, and never repeats the
// API's message, which carries the viewer's IP address.
func TestResolveStreamRefusals(t *testing.T) {
	for code, want := range map[string]error{
		"block": ErrIPBlocked, "needLogin": ErrNeedLogin, "needAdult": ErrNeedLogin, "needPw": live.ErrRoomPassword, "needFan": ErrFanLogin,
	} {
		c := site(t, onAirMedia, 403, `{"result":false,"message":"제재된 아이피입니다. 192.0.2.7","errorData":{"code":"`+code+`"}}`)
		if code != "block" {
			c.AutoProxy = func(string) bool { return true }
		}
		plan, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: "tester"})
		if plan.MediaClient != nil || !errors.Is(err, want) || strings.Contains(err.Error(), "192.0.2.7") || plan.Title != "방송" {
			t.Errorf("%s: %+v, %v", code, plan, err)
		}
	}
	c := site(t, onAirMedia, 403, `{"result":false,"errorData":{"code":"needFan"}}`)
	c.Cookies = func() string { return "sessKey=member" }
	if _, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: "tester"}); !errors.Is(err, ErrNeedPay) {
		t.Errorf("fan room for a member: %v", err)
	}
	c = site(t, onAirMedia, 403, `{"result":false,"errorData":{"code":"wrongPw"}}`)
	if _, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: "tester", Password: "no"}); !errors.Is(err, live.ErrWrongPassword) {
		t.Errorf("wrong password: %v", err)
	}
	c = site(t, onAirMedia, 200, `{"result":true,"PlayList":{"whip":[{"token":"x"}]}}`)
	if _, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: "tester"}); !errors.Is(err, ErrNoHLS) {
		t.Errorf("WebRTC-only room: %v", err)
	}
	c = site(t, onAirMedia, 400, `{"result":false,"errorData":{"code":"castEnd"}}`)
	if plan, err := c.ResolveStream(t.Context(), live.StreamRequest{RoomID: "tester"}); err != nil || plan.State != live.StateOffline {
		t.Errorf("ended room: %+v, %v", plan, err)
	}
}
