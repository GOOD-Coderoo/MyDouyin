// Package pandatv connects MyLive to PandaTV's (pandalive.co.kr) public web
// endpoints.
package pandatv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"douyin/internal/live"
	"douyin/internal/netproxy"
)

const (
	defaultAPIURL = "https://api.pandalive.co.kr/v1"
	originURL     = "https://www.pandalive.co.kr"
	maxBodyBytes  = 4 << 20
	pageSize      = 96 // the API refuses 200
)

// Why a room can't be played. The player shows these as they are.
var (
	ErrRoomNotFound = errors.New("没有找到这个 PandaTV 主播")
	ErrIPBlocked    = errors.New("PandaTV 限制了当前网络出口的 IP，无法播放")
	ErrNeedLogin    = errors.New("该直播间需要登录 PandaTV 或完成成人认证")
	ErrNeedPassword = errors.New("该直播间设有密码，暂不支持播放")
	ErrNeedPay      = errors.New("该直播间仅限粉丝或付费观众，暂不支持播放")
	ErrNeedCaptcha  = errors.New("PandaTV 要求人机验证，请稍后再试")
	ErrNoHLS        = errors.New("该直播间没有提供可播放的 HLS 直播流")
)

var directMedia = &http.Client{Transport: netproxy.NewTransport(nil)}

type Client struct {
	hc        *http.Client
	APIURL    string
	AutoProxy func(string) bool
	Cookies   func() string
}

var _ live.Provider = (*Client)(nil)

func NewClient(hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{hc: hc, APIURL: defaultAPIURL}
}

func (c *Client) Platform() live.Platform { return live.PlatformPandaTV }

func normalizeID(raw string) (string, bool) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if id == "" || len(id) > 64 {
		return "", false
	}
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' {
			continue
		}
		return "", false
	}
	return id, true
}

type media struct {
	Code      string `json:"code"`
	Title     string `json:"title"`
	UserID    string `json:"userId"`
	UserNick  string `json:"userNick"`
	Category  string `json:"category"`
	Viewers   int64  `json:"user"`
	IsLive    bool   `json:"isLive"`
	StartTime string `json:"startTime"` // Korea's clock
	OnAirType string `json:"onAirType"` // "live", or "rec" for a rerun on air
	Thumb     string `json:"thumbUrl"`
	Avatar    string `json:"userImg"`
}

func (m media) state() live.LiveState {
	switch {
	case !m.IsLive:
		return live.StateOffline
	case m.OnAirType == "rec":
		return live.StateReplay
	default:
		return live.StateLive
	}
}

func (m media) category() string {
	switch m.Category {
	case "music":
		return "音乐"
	case "talk":
		return "聊天"
	case "game":
		return "游戏"
	case "sports":
		return "体育"
	default:
		return ""
	}
}

type reply struct {
	Result    bool `json:"result"`
	ErrorData struct {
		Code string `json:"code"`
	} `json:"errorData"`
}

// post asks the API for path. A refusal comes with a 4xx status and the same
// JSON shape, so it is decoded into out too.
func (c *Client) post(ctx context.Context, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.APIURL, "/")+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", live.DesktopUA)
	req.Header.Set("Origin", originURL)
	req.Header.Set("Referer", originURL+"/")
	if path == "/member/login_info" {
		req.Header.Set("X-Device-Info", `{"t":"webPc","v":"1.0","ui":0}`)
	}
	if c.Cookies != nil && (path == "/live/play" || path == "/live/bookmark" || path == "/member/login_info") {
		if cookie := c.Cookies(); cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("pandatv: %s status %d", path, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(out); err != nil {
		return fmt.Errorf("pandatv: %s status %d: %w", path, resp.StatusCode, err)
	}
	return nil
}

// Visitors also receive sessKey and result=true, so check the account before saving.
func (c Client) VerifyLogin(ctx context.Context, cookie string) error {
	if cookie == "" {
		return errors.New("缺少 PandaTV 会话 Cookie")
	}
	c.Cookies = func() string { return cookie }
	var data struct {
		reply
		LoginInfo struct {
			UserInfo struct {
				IsLogin bool `json:"isLogin"`
			} `json:"userInfo"`
		} `json:"loginInfo"`
	}
	if err := c.post(ctx, "/member/login_info", url.Values{"loginYN": {"Y"}}, &data); err != nil {
		return errors.New("无法验证 PandaTV 登录状态，请稍后再试")
	}
	if !data.Result || !data.LoginInfo.UserInfo.IsLogin {
		return errors.New("PandaTV 未登录或会话已过期")
	}
	return nil
}

func (c *Client) AccountFollows(ctx context.Context) live.AccountFollows {
	if c.Cookies == nil || c.Cookies() == "" {
		return live.AccountFollows{Sync: live.FollowSignedOut}
	}
	out := live.AccountFollows{Sync: live.FollowSynced}
	for offset := 0; offset < 10*pageSize; {
		var data struct {
			reply
			List []struct {
				UserID   string `json:"userId"`
				UserNick string `json:"userNick"`
				Avatar   string `json:"userImg"`
				Media    media  `json:"media"`
			} `json:"list"`
			Page struct {
				Total int `json:"total"`
			} `json:"page"`
		}
		form := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(pageSize)}, "isLive": {"Y"}, "hideOnly": {"N"}}
		if err := c.post(ctx, "/live/bookmark", form, &data); err != nil {
			return live.AccountFollows{Err: err}
		}
		if !data.Result {
			return live.AccountFollows{Err: errors.New("无法读取 PandaTV 关注列表")}
		}
		for _, item := range data.List {
			id, ok := normalizeID(item.UserID)
			if !ok {
				continue
			}
			m := item.Media
			out.Rooms = append(out.Rooms, live.RoomStatus{
				Platform: live.PlatformPandaTV, RoomID: id, RealRoomID: m.Code,
				Anchor: item.UserNick, Avatar: item.Avatar, Title: m.Title, Category: m.category(), Cover: m.Thumb,
				State: live.StateLive, StartedAt: live.StartClock(m.StartTime, 9), CheckedAt: time.Now(),
			})
		}
		offset += len(data.List)
		if len(data.List) == 0 || offset >= data.Page.Total {
			return out
		}
	}
	out.Partial = true
	return out
}

func (c *Client) CheckStatus(ctx context.Context, roomID string) (live.RoomStatus, error) {
	id, ok := normalizeID(roomID)
	if !ok {
		return live.RoomStatus{}, ErrRoomNotFound
	}
	var data struct {
		reply
		Media  json.RawMessage `json:"media"` // [] or null while off air
		BJInfo struct {
			ID    string `json:"id"`
			Nick  string `json:"nick"`
			Thumb string `json:"thumbUrl"`
		} `json:"bjInfo"`
	}
	if err := c.post(ctx, "/member/bj", url.Values{"userId": {id}, "info": {"media"}}, &data); err != nil {
		return live.RoomStatus{}, err
	}
	if !data.Result || data.BJInfo.ID == "" {
		return live.RoomStatus{}, ErrRoomNotFound
	}
	var m media
	if len(data.Media) > 0 && data.Media[0] == '{' {
		if err := json.Unmarshal(data.Media, &m); err != nil {
			return live.RoomStatus{}, fmt.Errorf("pandatv: media: %w", err)
		}
	}
	return live.RoomStatus{
		Platform:   live.PlatformPandaTV,
		RoomID:     strings.ToLower(data.BJInfo.ID),
		RealRoomID: m.Code,
		Title:      strings.TrimSpace(m.Title),
		Anchor:     strings.TrimSpace(data.BJInfo.Nick),
		Category:   m.category(),
		Cover:      m.Thumb,
		Avatar:     data.BJInfo.Thumb,
		State:      m.state(),
		StartedAt:  live.StartClock(m.StartTime, 9),
		CheckedAt:  time.Now(),
	}, nil
}

// playError words a refusal by its code. The API's own message is Korean and
// can carry the viewer's IP address, so it is never passed on.
func playError(code string) error {
	switch code {
	case "block":
		return ErrIPBlocked
	case "needLogin", "needAdult":
		return ErrNeedLogin
	case "needPw", "wrongPw":
		return ErrNeedPassword
	case "needFan", "needCoin", "needCoinPurchase":
		return ErrNeedPay
	case "recaptcha":
		return ErrNeedCaptcha
	case "":
		return errors.New("PandaTV 拒绝了播放请求")
	default:
		return fmt.Errorf("PandaTV 拒绝了播放请求（%s）", code)
	}
}

type hlsList []struct {
	URL string `json:"url"`
}

// ResolveStream asks for the room before its stream, so a room that refuses
// to play still has its title and streamer: the plan comes with the error.
func (c *Client) ResolveStream(ctx context.Context, req live.StreamRequest) (live.StreamPlan, error) {
	st, err := c.CheckStatus(ctx, req.RoomID)
	if err != nil {
		return live.StreamPlan{}, err
	}
	referer := live.CanonicalURL(live.PlatformPandaTV, st.RoomID)
	plan := live.StreamPlan{
		Platform:   live.PlatformPandaTV,
		RoomID:     st.RoomID,
		RealRoomID: st.RealRoomID,
		Title:      st.Title,
		Anchor:     st.Anchor,
		Category:   st.Category,
		State:      live.StateLive, // a rerun streams like a live room
		Referer:    referer,
		Headers:    map[string]string{"Origin": originURL, "Referer": referer, "User-Agent": live.DesktopUA},
	}
	if st.State == live.StateOffline {
		plan.State = live.StateOffline
		return plan, nil
	}
	err = c.play(ctx, req, &plan)
	if errors.Is(err, ErrIPBlocked) && ctx.Err() == nil && c.AutoProxy != nil && c.AutoProxy(c.APIURL+"/live/play") {
		// Only retry an IP block on an automatically selected proxy. The HLS
		// master and segments need the same exit as the second play request.
		direct := NewClient(&http.Client{Transport: directMedia.Transport, Timeout: c.hc.Timeout})
		direct.APIURL, direct.Cookies = c.APIURL, c.Cookies
		plan.MediaClient = directMedia
		err = direct.play(ctx, req, &plan)
	}
	return plan, err
}

func (c *Client) play(ctx context.Context, req live.StreamRequest, plan *live.StreamPlan) error {
	var data struct {
		reply
		PlayList struct {
			HLS  hlsList `json:"hls"`
			HLS2 hlsList `json:"hls2"`
			HLS3 hlsList `json:"hls3"`
		} `json:"PlayList"`
	}
	if err := c.post(ctx, "/live/play", url.Values{"action": {"watch"}, "userId": {plan.RoomID}}, &data); err != nil {
		return err
	}
	if !data.Result {
		if data.ErrorData.Code == "castEnd" {
			plan.State = live.StateOffline
			return nil
		}
		return playError(data.ErrorData.Code)
	}
	for _, list := range []hlsList{data.PlayList.HLS, data.PlayList.HLS2, data.PlayList.HLS3} {
		for _, item := range list {
			if item.URL != "" {
				var err error
				plan.HlsURL, plan.Qualities, err = c.pickQuality(ctx, item.URL, plan.Headers, req)
				return err
			}
		}
	}
	return ErrNoHLS
}

func (c *Client) pickQuality(ctx context.Context, master string, headers map[string]string, req live.StreamRequest) (string, []live.Quality, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, master, nil)
	if err != nil {
		return "", nil, ErrNoHLS
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	resp, err := c.hc.Do(r)
	if err != nil {
		// A URL error includes the signed master URL in its message.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", nil, fmt.Errorf("pandatv: playlist: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("pandatv: playlist status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return "", nil, err
	}
	playlist := strings.TrimSpace(string(body))
	if !strings.HasPrefix(playlist, "#EXTM3U") {
		return "", nil, ErrNoHLS
	}
	picked, qualities := live.PickHLSVariant(playlist, resp.Request.URL, req)
	if picked == "" {
		return master, nil, nil // a single-quality playlist
	}
	return picked, qualities, nil
}

func (c *Client) rooms(ctx context.Context, form url.Values) ([]live.SearchRoom, bool, error) {
	form.Set("orderBy", "user")
	form.Set("onlyNewBj", "N")
	var data struct {
		reply
		List []media `json:"list"`
		Page struct {
			Page     int `json:"page"`
			LastPage int `json:"lastPage"`
		} `json:"page"`
	}
	if err := c.post(ctx, "/live", form, &data); err != nil {
		return nil, false, err
	}
	if !data.Result {
		return nil, false, fmt.Errorf("pandatv: live list refused (%s)", data.ErrorData.Code)
	}
	rooms := make([]live.SearchRoom, 0, len(data.List))
	for _, m := range data.List {
		if m.UserID == "" {
			continue
		}
		rooms = append(rooms, live.SearchRoom{
			Platform: live.PlatformPandaTV,
			RoomID:   strings.ToLower(m.UserID),
			Title:    strings.TrimSpace(m.Title),
			Anchor:   strings.TrimSpace(m.UserNick),
			Category: m.category(),
			Cover:    m.Thumb,
			Avatar:   m.Avatar,
			Online:   m.Viewers,
			State:    m.state(),
		})
	}
	return rooms, data.Page.Page < data.Page.LastPage, nil
}

func (c *Client) HotRooms(ctx context.Context, page int) ([]live.SearchRoom, bool, error) {
	return c.rooms(ctx, url.Values{
		"offset": {strconv.Itoa((max(1, page) - 1) * pageSize)},
		"limit":  {strconv.Itoa(pageSize)},
	})
}

// Search finds rooms on air by streamer or title.
func (c *Client) Search(ctx context.Context, keyword string, limit int) ([]live.SearchRoom, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, nil
	}
	rooms, _, err := c.rooms(ctx, url.Values{
		"offset":    {"0"},
		"limit":     {strconv.Itoa(min(max(1, limit), pageSize))},
		"searchVal": {keyword},
	})
	return rooms, err
}

func (c *Client) ConnectDanmaku(context.Context, string, func(live.DanmakuMsg)) error {
	return live.ErrChatUnavailable
}
