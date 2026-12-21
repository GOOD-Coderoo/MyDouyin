package app

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"douyin/internal/plugin"
)

// plugin_feed.go is the desktop for a plugin whose manifest says
// "layout": "feed" (MyZhihu), styled after www.zhihu.com Web at 125% desktop
// scale: a top header bar with horizontal tabs (关注·推荐·热榜·专栏·圈子·视频)
// and pill search box, and a centered two-column canvas (1255px max width:
// main Q&A timeline + 15px gap + 370px right rail).

const (
	pluginFeedScale      = 1.25
	pluginFeedMaxW       = 1255 // 1004 * 1.25
	pluginFeedSideW      = 370  // 296 * 1.25
	pluginFeedColGap     = 15   // 12 * 1.25
	pluginFeedSideMinW   = 1100
	pluginFeedHotPerPage = 10
	pluginFeedPageLimit  = 15
)

func feedPx(v float32) float32 { return v * pluginFeedScale }

var (
	iconVoteUp   = fillIcon(`<path d="M12 6 4.5 17h15z"/>`)
	iconVoteDown = fillIcon(`<path d="M12 18 4.5 7h15z"/>`)
	iconFlame    = fillIcon(`<path d="M12.9 2.3c.5 2.9-.9 4.7-2.2 6.2-1.2 1.3-2.4 2.6-2.4 4.8 0 1.4.8 2.6 2 3.1-.5-.8-.6-1.8-.1-2.8.4-.9 1.1-1.5 1.8-2.2.5 1.3 1.7 2.2 1.7 3.9 0 1.1-.5 2-1.2 2.7 2.8-.7 4.9-3.3 4.9-6.4 0-3.6-2.2-6.9-4.5-9.3zM7.6 9.6C5.9 11.2 5 13.1 5 15.1c0 3.6 3 6.5 6.8 6.5.8 0 1.5-.1 2.2-.4-1.4-.4-2.4-1.7-2.4-3.2 0-1.1.4-2.1 1.1-2.9-1.1.4-2.2.1-2.8-.8-.6-.8-.6-2-.1-3-.7.4-1.5.9-2.2 1.3z"/>`)
	iconBookOpen = strokeIcon(`<path d="M2 5.5A2.5 2.5 0 0 1 4.5 3H12v17H4.5A2.5 2.5 0 0 0 2 22.5z"/><path d="M22 5.5A2.5 2.5 0 0 0 19.5 3H12v17h7.5a2.5 2.5 0 0 1 2.5 2.5z"/>`)
)

// pluginFeed holds a feed-layout plugin's channels, per-tab lists, right-rail
// hot searches, and inline card expansion/comment/vote state.
type pluginFeed struct {
	chans       []plugin.ChannelSpec
	chansAuth   int8 // 1 signed out, 2 signed in
	chansBusy   bool
	chanID      string
	lists       map[string]*pluginCardList
	scroll      ui.ScrollState
	scrollOwner string

	hotSearch        []plugin.CatalogCard
	hotSearchLoaded  bool
	hotSearchLoading bool
	hotSearchErr     string
	hotSearchPage    int
	hotSearchGen     int

	expanded map[string]*pluginFeedExpanded
	comments map[string]*pluginFeedCommentBox
	votes    map[string]*pluginFeedVote
}

type pluginFeedExpanded struct {
	open    bool
	loading bool
	err     string
	chapter *plugin.ChapterContent
	gen     int
}

type pluginFeedCommentBox struct {
	open       bool
	sortLatest bool
	cm         *pluginComments
}

type pluginFeedVote struct {
	voted     bool
	downvoted bool
	collected bool
	delta     int64
	busyLike  bool
	busyCol   bool
	err       string
}

type pluginFeedQuestion struct {
	qid          string
	card         plugin.CatalogCard
	detail       *plugin.WorkDetail
	episodes     []plugin.EpisodeItem
	answers      map[string]*pluginFeedExpanded
	descExpanded bool
	loading      bool
	err          string
	scroll       ui.ScrollState
	gen          int
}

func pluginIsFeed(p *pluginApp) bool {
	return p != nil && p.manifest.Layout == plugin.LayoutFeed
}

func (f *pluginFeed) commentInputFocused(c *ui.Context) bool {
	if f == nil {
		return false
	}
	for _, box := range f.comments {
		if box != nil && box.open && box.cm != nil && c.Focused(box.cm.inputBox) {
			return true
		}
	}
	return false
}

func (p *pluginApp) feedChannels() []plugin.ChannelSpec {
	if len(p.feed.chans) > 0 {
		return p.feed.chans
	}
	return p.manifest.Channels
}

func (p *pluginApp) feedChannel() (plugin.ChannelSpec, bool) {
	chans := p.feedChannels()
	if p.feed.chanID != "" {
		for _, ch := range chans {
			if ch.ID == p.feed.chanID {
				return ch, true
			}
		}
	}
	// Default active tab matches zhihu.com: 推荐 ("recommend") when present.
	for _, ch := range chans {
		if ch.ID == "recommend" {
			return ch, true
		}
	}
	if len(chans) > 0 {
		return chans[0], true
	}
	return plugin.ChannelSpec{}, false
}

func (p *pluginApp) feedList(chanID string) *pluginCardList {
	if p.feed.lists == nil {
		p.feed.lists = map[string]*pluginCardList{}
	}
	l := p.feed.lists[chanID]
	if l == nil {
		l = newPluginCardList()
		p.feed.lists[chanID] = l
	}
	return l
}

func (p *pluginApp) feedExpanded(cardID string) *pluginFeedExpanded {
	if p.feed.expanded == nil {
		p.feed.expanded = map[string]*pluginFeedExpanded{}
	}
	exp := p.feed.expanded[cardID]
	if exp == nil {
		exp = &pluginFeedExpanded{}
		p.feed.expanded[cardID] = exp
	}
	return exp
}

func (p *pluginApp) feedCommentBox(cardID string) *pluginFeedCommentBox {
	if p.feed.comments == nil {
		p.feed.comments = map[string]*pluginFeedCommentBox{}
	}
	box := p.feed.comments[cardID]
	if box == nil {
		box = &pluginFeedCommentBox{cm: newPluginComments(cardID)}
		p.feed.comments[cardID] = box
	}
	return box
}

func (p *pluginApp) feedVote(cardID string) *pluginFeedVote {
	if p.feed.votes == nil {
		p.feed.votes = map[string]*pluginFeedVote{}
	}
	v := p.feed.votes[cardID]
	if v == nil {
		v = &pluginFeedVote{}
		p.feed.votes[cardID] = v
	}
	return v
}

func (a *app) pluginFeedEnsure(p *pluginApp) {
	if p == nil || p.inst == nil {
		return
	}
	a.pluginEnsureEmojis(p)
	if p.hasCap(plugin.CapCookieAuth) && !p.authChecked {
		return
	}
	if st := pluginAuthState(p); p.feed.chansAuth != st && !p.feed.chansBusy {
		a.pluginFeedLoadChannels(p, st)
	}
	if !p.feed.hotSearchLoaded && !p.feed.hotSearchLoading && p.feed.hotSearchErr == "" {
		a.pluginFeedLoadHotSearch(p)
	}
	ch, ok := p.feedChannel()
	if !ok {
		return
	}
	if l := p.feedList(ch.ID); !l.loaded && !l.loading && l.err == "" {
		a.pluginFeedLoad(p, ch.ID, false)
	}
}

func (a *app) pluginFeedOnAuthChanged(p *pluginApp) {
	if !pluginIsFeed(p) {
		return
	}
	p.feed.chansAuth = 0
	p.feed.lists = map[string]*pluginCardList{}
	p.feed.expanded = map[string]*pluginFeedExpanded{}
	p.feed.hotSearchLoaded = false
	p.feed.hotSearchErr = ""
	p.feed.hotSearchPage = 0
	a.pluginFeedLoadHotSearch(p)
	if ch, ok := p.feedChannel(); ok {
		a.pluginFeedLoad(p, ch.ID, false)
	}
	if top := p.top(); top != nil && top.kind == pluginPageFeedQuestion && top.feedQ != nil {
		a.pluginFeedLoadQuestion(p, top.feedQ)
	}
}

func (a *app) pluginFeedLoadChannels(p *pluginApp, st int8) {
	p.feed.chansBusy = true
	inst := p.inst
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		specs, err := inst.Channels(ctx)
		cancel()
		a.post(func() {
			if !a.pluginAlive(p) {
				return
			}
			p.feed.chansBusy = false
			p.feed.chansAuth = st
			if err == nil && len(specs) > 0 {
				p.feed.chans = specs
			}
		})
	}()
}

func (a *app) pluginFeedLoad(p *pluginApp, chanID string, more bool) {
	l := p.feedList(chanID)
	if l.loading || p.inst == nil {
		return
	}
	reqPage := 1
	if more {
		if !l.hasMore {
			return
		}
		reqPage = max(1, l.page)
	} else {
		l.reset()
	}
	l.loading = true
	l.err = ""
	gen := l.gen
	limit := pluginFeedPageLimit
	if chanID == "hot" {
		limit = 50
	}
	q := plugin.BrowseQuery{Kind: chanID, Page: reqPage, Limit: limit}
	inst := p.inst
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pluginRequestTimeout)
		res, err := inst.BrowseCatalog(ctx, q)
		cancel()
		a.post(func() {
			if !a.pluginAlive(p) || l.gen != gen {
				return
			}
			l.loading = false
			if err != nil {
				l.err = err.Error()
				return
			}
			l.loaded = true
			added := l.appendUnique(res.Cards)
			l.page = reqPage + 1
			l.hasMore = res.HasMore && added > 0
		})
	}()
}

func (a *app) pluginFeedLoadHotSearch(p *pluginApp) {
	if p == nil || p.inst == nil || p.feed.hotSearchLoading {
		return
	}
	p.feed.hotSearchLoading = true
	p.feed.hotSearchErr = ""
	p.feed.hotSearchGen++
	gen := p.feed.hotSearchGen
	inst := p.inst
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pluginRequestTimeout)
		res, err := inst.BrowseCatalog(ctx, plugin.BrowseQuery{
			Page:    1,
			Limit:   30,
			Filters: map[string]string{"list": "hot_search"},
		})
		cancel()
		a.post(func() {
			if !a.pluginAlive(p) || p.feed.hotSearchGen != gen {
				return
			}
			p.feed.hotSearchLoading = false
			if err != nil {
				p.feed.hotSearchErr = err.Error()
				return
			}
			p.feed.hotSearchLoaded = true
			p.feed.hotSearch = res.Cards
			p.feed.hotSearchPage = 0
		})
	}()
}

func (a *app) pluginFeedSelect(p *pluginApp, chanID string) {
	if len(p.stack) == 0 && p.root == pluginRootFeed {
		if cur, ok := p.feedChannel(); ok && cur.ID == chanID {
			p.feed.scrollOwner = ""
			a.pluginFeedLoad(p, chanID, false)
			return
		}
	}
	for len(p.stack) > 0 {
		a.pluginPopFor(p)
	}
	p.root = pluginRootFeed
	p.feed.chanID = chanID
	a.pluginEnsureLoadedFor(p)
}

func (a *app) pluginFeedToggleExpand(p *pluginApp, card plugin.CatalogCard) {
	exp := p.feedExpanded(card.ID)
	if exp.open {
		exp.open = false
		return
	}
	exp.open = true
	if exp.chapter != nil || exp.loading {
		return
	}
	a.pluginFeedLoadChapter(p, exp, card.ID, "")
}

func (a *app) pluginFeedLoadChapter(p *pluginApp, exp *pluginFeedExpanded, bookID, itemID string) {
	cr := pluginReaderOf(p)
	if cr == nil || exp.loading {
		return
	}
	exp.loading = true
	exp.err = ""
	exp.gen++
	gen := exp.gen
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pluginRequestTimeout)
		ch, err := cr.ReadChapter(ctx, bookID, itemID)
		cancel()
		a.post(func() {
			if !a.pluginAlive(p) || exp.gen != gen {
				return
			}
			exp.loading = false
			if err != nil {
				exp.err = err.Error()
				return
			}
			exp.chapter = &ch
		})
	}()
}

func (a *app) pluginFeedToggleVote(p *pluginApp, workID string, wantUp bool) {
	if !p.authInfo.SignedIn {
		a.pluginOpenAuth(p)
		return
	}
	v := p.feedVote(workID)
	if v.busyLike {
		return
	}
	ia, ok := p.inst.(plugin.Interactor)
	if !ok || !p.hasCap(plugin.CapInteract) {
		return
	}
	prevVoted, prevDown, prevDelta := v.voted, v.downvoted, v.delta
	var on bool
	if wantUp {
		v.voted = !v.voted
		v.downvoted = false
		on = v.voted
		v.delta += onOff(on, int64(1), -1)
	} else {
		if v.voted {
			v.voted = false
			v.delta--
			on = false
		} else {
			v.downvoted = !v.downvoted
			return
		}
	}
	v.busyLike = true
	v.err = ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pluginRequestTimeout)
		err := ia.Interact(ctx, workID, plugin.InteractLike, on)
		cancel()
		a.post(func() {
			if !a.pluginAlive(p) {
				return
			}
			v.busyLike = false
			if err != nil {
				v.voted, v.downvoted, v.delta = prevVoted, prevDown, prevDelta
				v.err = err.Error()
			}
		})
	}()
}

func (a *app) pluginFeedToggleCollect(p *pluginApp, workID string) {
	if !p.authInfo.SignedIn {
		a.pluginOpenAuth(p)
		return
	}
	v := p.feedVote(workID)
	if v.busyCol {
		return
	}
	ia, ok := p.inst.(plugin.Interactor)
	if !ok || !p.hasCap(plugin.CapInteract) {
		return
	}
	v.collected = !v.collected
	on := v.collected
	v.busyCol = true
	v.err = ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pluginRequestTimeout)
		err := ia.Interact(ctx, workID, plugin.InteractCollect, on)
		cancel()
		a.post(func() {
			if !a.pluginAlive(p) {
				return
			}
			v.busyCol = false
			if err != nil {
				v.collected = !on
				v.err = err.Error()
			}
		})
	}()
}

func feedCommentLikeState(p *pluginApp, commentID string, origLiked bool, origCount int64) (liked bool, count int64) {
	liked = origLiked
	count = origCount
	if p != nil && p.feed.votes != nil {
		if v := p.feed.votes["comment:"+commentID]; v != nil && v.delta != 0 {
			liked = v.delta > 0
			count = max(int64(0), origCount+v.delta)
		}
	}
	return liked, count
}

func (a *app) pluginFeedToggleCommentLike(p *pluginApp, commentID string, origLiked bool) {
	if !p.authInfo.SignedIn {
		a.pluginOpenAuth(p)
		return
	}
	key := "comment:" + commentID
	v := p.feedVote(key)
	if v.busyLike {
		return
	}
	ia, ok := p.inst.(plugin.Interactor)
	if !ok || !p.hasCap(plugin.CapInteract) {
		return
	}
	curLiked := origLiked
	if v.delta != 0 {
		curLiked = v.delta > 0
	}
	wantOn := !curLiked
	prevVoted, prevDelta := v.voted, v.delta
	v.voted = wantOn
	if wantOn == origLiked {
		v.delta = 0
	} else if wantOn {
		v.delta = 1
	} else {
		v.delta = -1
	}
	v.busyLike = true
	v.err = ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pluginRequestTimeout)
		err := ia.Interact(ctx, key, plugin.InteractLike, wantOn)
		cancel()
		a.post(func() {
			if !a.pluginAlive(p) {
				return
			}
			v.busyLike = false
			if err != nil {
				v.voted, v.delta = prevVoted, prevDelta
				v.err = err.Error()
			}
		})
	}()
}

func (a *app) pluginFeedOpenTitle(p *pluginApp, card plugin.CatalogCard) {
	if p == nil {
		return
	}
	switch card.ContentKind {
	case "video", plugin.ContentKindGallery:
		a.pluginOpenCardFor(p, card)
		return
	case plugin.ContentKindList:
		a.pluginOpenListFor(p, card.Title, card.ID)
		return
	}
	if strings.HasPrefix(card.ID, "article:") {
		a.pluginOpenReaderWork(p, card)
		return
	}
	workID := pluginFirstNonEmpty(card.WorkID, card.ID)
	if strings.HasPrefix(workID, "question:") {
		a.pluginFeedOpenQuestion(p, workID, card)
		return
	}
	a.pluginOpenReaderWork(p, card)
}

func (a *app) pluginFeedOpenQuestion(p *pluginApp, qid string, card plugin.CatalogCard) {
	if p == nil || strings.TrimSpace(qid) == "" {
		return
	}
	qCard := card
	qCard.ID = qid
	qCard.WorkID = qid
	qCard.ContentKind = "question"
	fq := &pluginFeedQuestion{
		qid:     qid,
		card:    qCard,
		answers: map[string]*pluginFeedExpanded{},
	}
	pg := &pluginPage{
		kind:  pluginPageFeedQuestion,
		title: pluginFirstNonEmpty(card.Title, qid),
		feedQ: fq,
	}
	p.push(pg)
	a.pluginFeedLoadQuestion(p, fq)
}

func (a *app) pluginFeedLoadQuestion(p *pluginApp, fq *pluginFeedQuestion) {
	if p == nil || p.inst == nil || fq == nil || fq.loading {
		return
	}
	fq.loading = true
	fq.err = ""
	fq.gen++
	gen := fq.gen
	inst := p.inst
	qid := fq.qid
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pluginRequestTimeout)
		det, derr := inst.Detail(ctx, qid)
		eps, eerr := inst.AllEpisodes(ctx, qid)
		cancel()
		a.post(func() {
			if !a.pluginAlive(p) || fq.gen != gen {
				return
			}
			fq.loading = false
			if derr != nil && eerr != nil {
				fq.err = derr.Error()
				return
			}
			if derr == nil {
				fq.detail = &det
				if det.Card.Title != "" {
					fq.card.Title = det.Card.Title
				}
				if det.Description != "" {
					fq.card.Description = det.Description
				}
				if det.Card.Remarks != "" {
					fq.card.Remarks = det.Card.Remarks
				}
				if len(det.Card.Genres) > 0 {
					fq.card.Genres = det.Card.Genres
				}
				if det.Card.Score != "" {
					fq.card.Score = det.Card.Score
				}
			}
			if eerr == nil {
				fq.episodes = eps
				if fq.answers == nil {
					fq.answers = map[string]*pluginFeedExpanded{}
				}
				// Auto-load top 3 answers so the question page reads immediately like zhihu.com.
				for i := 0; i < len(eps) && i < 3; i++ {
					ep := eps[i]
					if strings.HasPrefix(ep.ID, "guest:") {
						continue
					}
					exp := fq.answers[ep.ID]
					if exp == nil {
						exp = &pluginFeedExpanded{open: true}
						fq.answers[ep.ID] = exp
					} else {
						exp.open = true
					}
					a.pluginFeedLoadChapter(p, exp, qid, ep.ID)
				}
			}
		})
	}()
}

// ---------- Colors & Geometry Helpers ----------

func feedBackdropColor() ui.Color {
	return onOff(pal.dark, pal.bg, ui.Hex("#F4F6F9"))
}

func feedLinkColor() ui.Color {
	return onOff(pal.dark, ui.Hex("#5AA2FF"), ui.Hex("#175199"))
}

func feedBlueTextColor() ui.Color {
	return onOff(pal.dark, ui.Hex("#5AA2FF"), pal.accent)
}

func feedMutedColor() ui.Color {
	return onOff(pal.dark, pal.muted, ui.Hex("#8491A5"))
}

func feedTopicBgColor() ui.Color {
	return onOff(pal.dark, pal.accent.Alpha(0.18), ui.Hex("#EEF5FE"))
}

func feedHotColor() ui.Color {
	return ui.Hex("#FF5A1F")
}

func feedRankTopColor() ui.Color {
	return ui.Hex("#F77A31")
}

func feedRankRestColor() ui.Color {
	return onOff(pal.dark, pal.muted, ui.Hex("#9196A1"))
}

func feedCardAuthor(card plugin.CatalogCard) string {
	if len(card.Actors) > 0 {
		if s := strings.TrimSpace(card.Actors[0]); s != "" {
			return s
		}
	}
	return ""
}

func feedCardHeadline(card plugin.CatalogCard) string {
	if len(card.Directors) > 0 {
		if s := strings.TrimSpace(card.Directors[0]); s != "" {
			return s
		}
	}
	return ""
}

func feedFormatVoteCount(n int64) string {
	if n <= 0 {
		return "0"
	}
	if uiEnglish.Load() {
		return countEnglish(n)
	}
	if n >= 100_000_000 {
		s := strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1e8), ".0")
		return s + " 亿"
	}
	if n >= 10_000 {
		s := strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1e4), ".0")
		return s + " 万"
	}
	return strconv.FormatInt(n, 10)
}

func feedParseQuestionStats(progress string) (followers, visits string) {
	for _, part := range strings.Split(progress, "·") {
		p := strings.TrimSpace(part)
		if rest, ok := strings.CutPrefix(p, "关注者"); ok {
			followers = strings.TrimSpace(rest)
		} else if rest, ok := strings.CutPrefix(p, "被浏览"); ok {
			visits = strings.TrimSpace(rest)
		}
	}
	return followers, visits
}

func feedParseEpisodeAuthor(title string) (author string, votes int64) {
	parts := strings.Split(title, "·")
	if len(parts) > 0 {
		author = strings.TrimSpace(parts[0])
	}
	if len(parts) > 1 {
		s := strings.TrimSpace(parts[1])
		s = strings.TrimSuffix(s, "赞同")
		s = strings.TrimSpace(s)
		if strings.HasSuffix(s, "万") {
			if f, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "万")), 64); err == nil {
				votes = int64(f * 10000)
			}
		} else if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			votes = n
		}
	}
	return author, votes
}

func (a *app) pluginSquareAvatar(c *ui.Context, p *pluginApp, avatarURL, author string, size, radius float32) {
	key := "@cmav:" + avatarURL
	edge := avatarEdge
	if size > 56 {
		key = "@cmav320:" + avatarURL
		edge = thumbEdge
	}
	box := ui.Box(c.Key("sqav:"+avatarURL+":"+author)).Size(size, size).Radius(radius).Clip().Shrink(0).Background(pal.pillBg).Center()
	box.Children(func() {
		if avatarURL != "" && p.img != nil {
			if bmp := p.img.getKeyed(key, avatarURL, edge); bmp != nil {
				ui.Image(c, bmp).Absolute().Top(0).Bottom(0).Left(0).Right(0).Fit(ui.Cover).PassThrough()
				return
			}
		}
		r := []rune(author)
		initial := "?"
		if len(r) > 0 {
			initial = string(r[0])
		}
		rawText(c, initial).FontSize(size * 0.44).FontWeight(700).TextColor(pal.muted)
	})
}

func feedFollowTarget(card plugin.CatalogCard) string {
	if tok := strings.TrimSpace(card.AuthorToken); tok != "" {
		id := pluginFirstNonEmpty(card.AuthorID, tok)
		return "user:" + id + ":" + tok
	}
	if id := strings.TrimSpace(card.AuthorID); id != "" {
		return "user:" + id + ":" + id
	}
	return card.ID
}

// ---------- Top Navigation Bar (zhihu.com header) ----------

func (a *app) pluginFeedTopBar(c *ui.Context, p *pluginApp) {
	prefix := "pl-" + p.id
	winW, _ := a.roomSize(c)

	ui.Column(c.Key(prefix + "-feed-topbar-wrap")).FillWidth().Background(pal.raised).Children(func() {
		ui.Row(c.Key(prefix+"-topbar")).Height(topBarHeight-1).Padding(0, 8, 0, brandBarLeft()).Gap(4).
			AlignItems(ui.Center).DragWindow().Children(func() {
			a.topLeft(c, prefix+"-top-left", func() {
				if top := p.top(); top != nil {
					if iconButton(c.Key(prefix+"-back"), iconBack, 18, pal.muted, "返回").Clicked() {
						a.pluginPopFor(p)
					}
					if top.kind != pluginPagePlayer && top.title != "" {
						rawText(c, top.title).FontSize(14.5).FontWeight(600).TextColor(pal.text).SingleLine().Shrink(1).MinWidth(0).MaxWidth(150)
					}
				} else {
					a.brandSwitcher(c)
				}
			})

			// Compute a safe horizontal span between topLeft and topRight,
			// aligned with the centered 1004px canvas when room allows.
			leftBound := a.topLeftEnd
			if leftBound <= 0 {
				leftBound = brandBarLeft() + 148
			}
			rightBound := a.topRightX
			if rightBound <= 0 {
				rightBound = winW - 260
			}
			safeL := leftBound + 12
			safeR := rightBound - 12
			avail := max(0, safeR-safeL)

			canvasLeft := max(float32(20), (winW-pluginFeedMaxW)/2)
			barLeft := max(safeL, canvasLeft)
			barW := min(float32(pluginFeedMaxW), safeR-barLeft)
			if barW < 420 && avail > barW {
				barLeft = safeL
				barW = avail
			}

			chans := p.feedChannels()
			cur, _ := p.feedChannel()
			onRoot := p.top() == nil

			ui.Row(c.Key(prefix + "-feed-nav")).Absolute().Top(0).Left(barLeft).Width(barW).Height(topBarHeight - 1).
				Gap(onOff(barW >= 620, float32(14), 8)).AlignItems(ui.Center).Children(func() {
				tabGap := onOff(barW >= 720, float32(6), 2)
				tabPad := onOff(barW >= 720, float32(12), 7)
				ui.Row(c.Key(prefix + "-feed-tabs")).Gap(tabGap).Height(topBarHeight - 1).AlignItems(ui.Stretch).Shrink(0).Children(func() {
					for _, ch := range chans {
						spec := ch
						active := onRoot && spec.ID == cur.ID
						lbl := pluginFirstNonEmpty(spec.Title, spec.ID)
						btn := ui.ButtonBase(c.Key(prefix + "-feed-tab:" + spec.ID)).Height(topBarHeight - 1).
							PaddingX(tabPad).Center().FocusRing(false).Label(rawStr(lbl))
						hovered := btn.Hovered()
						btn.Children(func() {
							rawText(c, lbl).FontSize(onOff(active, float32(19.5), 18.5)).FontWeight(onOff(active, 700, 400)).
								TextColor(onOff(active, pal.strong, onOff(hovered, pal.strong, feedMutedColor()))).SingleLine()
							if active {
								ui.Row(c).Absolute().Bottom(0).Left(0).Right(0).Justify(ui.Center).PassThrough().Children(func() {
									ui.Box(c).Width(34).Height(4).Radius(2).Background(pal.accent).PassThrough()
								})
							}
						})
						if btn.Clicked() {
							a.pluginFeedSelect(p, spec.ID)
						}
					}
				})

				if p.hasCap(plugin.CapSearch) && barW >= 440 {
					focused := c.Focused(p.searchBox)
					searchBg := onOff(focused, pal.searchFocus, onOff(pal.dark, pal.searchTint, ui.Hex("#F6F6F6")))
					searchBd := onOff(focused, pal.accent.Alpha(0.55), pal.searchBorder)
					field := ui.Row(c.Key(prefix+"-search-field")).Grow(1).MinWidth(160).MaxWidth(420).Height(40).
						Radius(20).Padding(0, 8, 0, 16).Gap(6).AlignItems(ui.Center).
						Background(searchBg).Border(1, searchBd)
					p.searchFieldEl = field
					field.Children(func() {
						in := ui.TextInputBase(c.Key(prefix+"-search"), &p.searchQuery).Bind(&p.searchBox).
							Grow(1).MinWidth(0).Placeholder(tl(p.searchPlaceholder())).FontSize(15.5).
							Label(tl("搜索 " + p.displayLabel()))
						if in.Submitted() {
							a.pluginSearchFor(p, p.searchQuery)
						} else if in.Changed() {
							a.pluginSuggestFor(p)
						}
						if p.searchQuery != "" {
							if iconButton(c.Key(prefix+"-search-clear"), iconClose, 14, pal.muted, "清空搜索").Clicked() {
								p.searchQuery = ""
								p.suggests, p.sugFor = nil, ""
								p.sugSeq++
							}
						}
						goBtn := ui.ButtonBase(c.Key(prefix+"-go")).Size(32, 32).Radius(16).Center().
							FocusRing(false).Label(tl("搜索按钮"))
						if goBtn.Hovered() {
							goBtn.Background(pal.hover)
						}
						goBtn.Children(func() {
							ui.Icon(c, iconSearch).Size(16.5, 16.5).TextColor(onOff(goBtn.Hovered(), pal.accent, pal.muted))
						})
						if goBtn.Clicked() {
							a.pluginSearchFor(p, p.searchQuery)
						}
					})
				}
			})
		})
		ui.Box(c.Key(prefix + "-topbar-line")).Height(1).FillWidth().Background(pal.hairline)
	})
}

// ---------- Two-Column zhihu.com Canvas ----------

func (a *app) pluginFeedCanvas(c *ui.Context, p *pluginApp, scrollKey string, scroll *ui.ScrollState, mainBody func(mainW float32)) {
	winW, _ := a.roomSize(c)
	showSide := winW >= pluginFeedSideMinW
	padX := float32(20)
	containerW := min(float32(pluginFeedMaxW), max(360, winW-padX*2-barGutter))
	mainW := containerW
	if showSide {
		mainW = max(360, containerW-pluginFeedSideW-pluginFeedColGap)
	}

	a.registerBackToTopScroll(scroll)
	ui.Scroll(c.Key(scrollKey)).Grow(1).FillWidth().Background(feedBackdropColor()).
		Padding(feedPx(12), padX+barGutter, feedPx(32), padX).TrackScroll(scroll).Children(func() {
		ui.Row(c.Key(scrollKey + ":center")).FillWidth().Justify(ui.Center).Children(func() {
			ui.Row(c.Key(scrollKey + ":cols")).Width(containerW).Gap(pluginFeedColGap).AlignItems(ui.Start).Children(func() {
				ui.Column(c.Key(scrollKey + ":main")).Width(mainW).Gap(feedPx(10)).Children(func() {
					mainBody(mainW)
				})
				if showSide {
					a.pluginFeedRightRail(c, p, scrollKey+":side")
				}
			})
		})
	})
}

func (a *app) pluginFeedView(c *ui.Context, p *pluginApp) {
	ch, ok := p.feedChannel()
	if !ok {
		return
	}
	prefix := "pl-" + p.id + "-feed"
	l := p.feedList(ch.ID)
	if p.feed.scrollOwner != ch.ID {
		p.feed.scrollOwner = ch.ID
		p.feed.scroll = ui.ScrollState{}
	}

	a.pluginFeedCanvas(c, p, prefix+"-scroll:"+ch.ID, &p.feed.scroll, func(mainW float32) {
		if !p.authInfo.SignedIn && ch.ID == "recommend" {
			a.pluginFeedGuestNotice(c, p, prefix+":guest-banner")
		}

		if len(l.items) == 0 {
			if pluginFeedNeedsAuth(p, l) {
				a.pluginFeedAuthPromptCard(c, p, prefix+":auth:"+ch.ID)
				return
			}
			a.pluginErrorBanner(c, prefix+":"+ch.ID, l.err, func() { a.pluginFeedLoad(p, ch.ID, false) })
			switch {
			case l.loading || (!l.loaded && l.err == ""):
				a.pluginFeedEmptySheet(c, prefix+":loading:"+ch.ID, "正在加载内容…")
			case l.loaded:
				a.pluginFeedEmptySheet(c, prefix+":empty:"+ch.ID, "这里暂时没有内容")
			}
			return
		}

		ui.Column(c.Key(prefix+"-sheet:"+ch.ID)).FillWidth().Radius(4).Background(pal.raised).
			Border(1, pal.cardBorder).Children(func() {
			for idx, card := range l.items {
				if idx > 0 {
					ui.Box(c).Height(1).FillWidth().Background(pal.hairline)
				}
				if ch.ID == "hot" {
					a.pluginFeedHotRow(c, p, fmt.Sprintf("%s-hot:%d:%s", prefix, idx, card.ID), idx+1, card, mainW)
				} else {
					a.pluginFeedCard(c, p, fmt.Sprintf("%s-card:%s:%d:%s", prefix, ch.ID, idx, card.ID), card, mainW)
				}
			}
		})

		a.pluginErrorBanner(c, prefix+":more:"+ch.ID, l.err, func() { a.pluginFeedLoad(p, ch.ID, true) })
		a.pluginLoadMoreBtn(c, prefix+":"+ch.ID, &l.auto, len(l.items), l.loading, l.hasMore, l.err, func() {
			a.pluginFeedLoad(p, ch.ID, true)
		})
	})
}

func pluginFeedNeedsAuth(p *pluginApp, l *pluginCardList) bool {
	if l == nil || l.err == "" || p.authInfo.SignedIn {
		return false
	}
	return pluginGuestRefused(p, l) || strings.Contains(l.err, "登录")
}

func (a *app) pluginFeedGuestNotice(c *ui.Context, p *pluginApp, key string) {
	ui.Row(c.Key(key)).FillWidth().Padding(feedPx(12), feedPx(16)).Gap(feedPx(12)).Radius(5).AlignItems(ui.Center).
		Background(pal.raised).Border(1, pal.cardBorder).Children(func() {
		ui.Text(c, tl("当前未登录知乎，正展示实时精选问答；登录后同步关注动态、个性化推荐与赞同评论")).
			FontSize(16).LineHeight(1.45).TextColor(pal.muted).Grow(1).Shrink(1).MinWidth(0)
		btn := ui.ButtonBase(c.Key(key + ":login")).Height(38).PaddingX(18).Radius(19).Center().
			FocusRing(false).Label(tl("登录知乎"))
		btn.Background(onOff(btn.Hovered(), pal.accent.Alpha(0.88), pal.accent))
		btn.Children(func() {
			ui.Text(c, tl("登录知乎")).FontSize(15.5).FontWeight(600).TextColor(white).SingleLine()
		})
		if btn.Clicked() {
			a.pluginOpenAuth(p)
		}
	})
}

func (a *app) pluginFeedAuthPromptCard(c *ui.Context, p *pluginApp, key string) {
	ui.Column(c.Key(key)).FillWidth().Padding(feedPx(32), feedPx(24)).Gap(feedPx(14)).Radius(5).AlignItems(ui.Center).
		Background(pal.raised).Border(1, pal.cardBorder).Children(func() {
		ui.Icon(c, iconUser).Size(35, 35).TextColor(pal.accent)
		ui.Text(c, tl("需要登录知乎账号才能查看该频道内容")).FontSize(18.5).FontWeight(600).TextColor(pal.strong)
		ui.Row(c).Gap(feedPx(10)).AlignItems(ui.Center).Children(func() {
			loginBtn := ui.ButtonBase(c.Key(key + ":login")).Height(42).PaddingX(22).Radius(5).Center().
				FocusRing(false).Label(tl("登录知乎"))
			loginBtn.Background(onOff(loginBtn.Hovered(), pal.accent.Alpha(0.88), pal.accent))
			loginBtn.Children(func() {
				ui.Text(c, tl("登录知乎")).FontSize(17).FontWeight(600).TextColor(white).SingleLine()
			})
			if loginBtn.Clicked() {
				a.pluginOpenAuth(p)
			}

			hotBtn := ui.ButtonBase(c.Key(key+":hot")).Height(42).PaddingX(20).Radius(5).Center().
				FocusRing(false).Label(tl("查看热榜")).
				Background(onOff(false, pal.hover, ui.Transparent)).Border(1, pal.accent.Alpha(0.55))
			if hotBtn.Hovered() {
				hotBtn.Background(pal.accent.Alpha(0.08))
			}
			hotBtn.Children(func() {
				ui.Text(c, tl("查看热榜")).FontSize(17).FontWeight(500).TextColor(pal.accent).SingleLine()
			})
			if hotBtn.Clicked() {
				a.pluginFeedSelect(p, "hot")
			}
		})
	})
}

func (a *app) pluginFeedEmptySheet(c *ui.Context, key, msg string) {
	ui.Row(c.Key(key)).FillWidth().Padding(feedPx(36), feedPx(20)).Radius(5).Justify(ui.Center).
		Background(pal.raised).Border(1, pal.cardBorder).Children(func() {
		ui.Text(c, tl(msg)).FontSize(17).TextColor(pal.muted)
	})
}

// ---------- Feed Card (推荐 / 关注 / 专栏 / 圈子 / 视频 / Search) ----------

func (a *app) pluginFeedCard(c *ui.Context, p *pluginApp, key string, card plugin.CatalogCard, mainW float32) {
	title := pluginFirstNonEmpty(card.Title, card.ID)
	exp := p.feedExpanded(card.ID)
	author := feedCardAuthor(card)
	headline := feedCardHeadline(card)
	excerpt := strings.TrimSpace(card.Description)
	isPin := card.ContentKind == "pin" || card.ContentKind == plugin.ContentKindGallery
	isList := card.ContentKind == plugin.ContentKindList

	ui.Column(c.Key(key)).FillWidth().Padding(feedPx(18), feedPx(20)).Gap(feedPx(10)).Children(func() {
		// 0. Optional Follow / Moment Action Verb Header (e.g. "曾加 回答了问题 · 2 小时前")
		if area := strings.TrimSpace(card.Area); area != "" {
			rawText(c, area).FontSize(17).TextColor(feedMutedColor()).SingleLine()
		}

		// 1. Header: Author-first for 圈子 (pin/gallery), bold Question/Article Title otherwise
		if isPin && author != "" {
			ui.Row(c.Key(key+":pin-head")).FillWidth().Gap(feedPx(10)).AlignItems(ui.Center).Children(func() {
				a.pluginPersonButton(c, p, key+":pin-author", plugin.NoteUser{
					ID:    card.AuthorID,
					Name:  author,
					Token: card.AuthorToken,
				}, func(hovered bool) {
					ui.Row(c).Gap(feedPx(10)).AlignItems(ui.Center).Children(func() {
						a.pluginSquareAvatar(c, p, card.AvatarURL, author, 45, 7)
						ui.Column(c).Gap(3).Shrink(1).MinWidth(0).Children(func() {
							rawText(c, author).FontSize(18.5).FontWeight(700).
								TextColor(onOff(hovered, pal.accent, pal.strong)).SingleLine()
							sub := pluginFirstNonEmpty(headline, card.Remarks)
							if sub != "" && sub != author {
								rawText(c, sub).FontSize(15.5).TextColor(feedMutedColor()).SingleLine()
							}
						})
					})
				})
				ui.Box(c).Grow(1)
				a.pluginFeedFollowButton(c, p, key+":pin-follow", card)
			})
		} else {
			titleBtn := ui.ButtonBase(c.Key(key + ":title")).FillWidth().Justify(ui.Start).
				FocusRing(false).Label(rawStr(title))
			hovered := titleBtn.Hovered()
			titleBtn.Children(func() {
				rawText(c, title).FontSize(22.5).FontWeight(700).LineHeight(1.45).MaxLines(2).
					TextColor(onOff(hovered, feedLinkColor(), pal.strong))
			})
			if titleBtn.Clicked() {
				a.pluginFeedOpenTitle(p, card)
			}
		}

		// 2. Body: collapsed vs inline-expanded
		if exp.open && !isList {
			a.pluginFeedExpandedBody(c, p, key+":exp", card, exp, mainW-feedPx(40), !isPin)
		} else {
			textW := max(float32(240), mainW-50)
			if card.PosterURL != "" {
				covW := float32(238)
				if card.ContentKind == plugin.ContentKindList {
					covW = 110
				}
				textW = max(float32(200), mainW-50-covW-20)
			}
			a.pluginFeedCollapsedBody(c, p, key+":col", card, author, excerpt, isPin, textW)
		}

		// 3. Bottom Action Bar (hidden for list containers like columns/favlists)
		if !isList {
			a.pluginFeedActionBar(c, p, key+":act", card, exp)

			// 4. Inline Bordered Comments Panel (when toggled open)
			if cb := p.feed.comments[card.ID]; cb != nil && cb.open {
				commentN, _ := strconv.Atoi(strings.TrimSpace(card.Score))
				a.pluginFeedInlineComments(c, p, key+":cm", cb, commentN)
			}
		}
	})
}

func (a *app) pluginFeedFollowButton(c *ui.Context, p *pluginApp, key string, card plugin.CatalogCard) {
	if !p.hasCap(plugin.CapInteract) {
		return
	}
	target := feedFollowTarget(card)
	if target == "" {
		return
	}
	st := p.noteState(target, &plugin.NoteSocial{})
	following := st.social.Following
	lbl := onOff(following, "已关注", "+ 关注")
	btn := ui.ButtonBase(c.Key(key)).Height(38).PaddingX(15).Radius(5).Center().Shrink(0).
		FocusRing(false).Label(tl(lbl))
	bg := onOff(following, pal.well, onOff(btn.Hovered(), pal.accent.Alpha(0.16), pal.accent.Alpha(0.10)))
	fg := onOff(following, feedMutedColor(), feedBlueTextColor())
	btn.Background(bg).Children(func() {
		ui.Text(c, tl(lbl)).FontSize(17).FontWeight(600).TextColor(fg).SingleLine()
	})
	if btn.Clicked() {
		a.pluginInteract(p, st, target, plugin.InteractFollow)
	}
}

// feedTruncateInlinePreview collapses whitespace and truncates s to fit
// roughly `lines` lines inside availW at fontSize, leaving room for an inline
// tail link such as "… 阅读全文 ∨" (~7.5 em). Emoji tokens like [飙泪笑] are
// kept intact so truncation never splits inside a bracketed emoji name.
func feedTruncateInlinePreview(s string, availW, fontSize float32, lines int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimRight(s, ".… ")
	if s == "" {
		return ""
	}
	if fontSize <= 0 {
		fontSize = 18.5
	}
	if lines <= 0 {
		lines = 2
	}
	budget := max(20.0, float64(availW/fontSize)*float64(lines)-7.5)
	runes := []rune(s)
	var b strings.Builder
	var used float64
	for i := 0; i < len(runes); {
		if runes[i] == '[' {
			end := -1
			limit := min(len(runes), i+18)
			for j := i + 1; j < limit; j++ {
				if runes[j] == '[' || runes[j] == '\n' {
					break
				}
				if runes[j] == ']' {
					if j > i+1 {
						end = j
					}
					break
				}
			}
			if end > 0 {
				const emojiW = 1.3
				if used+emojiW > budget {
					break
				}
				for k := i; k <= end; k++ {
					b.WriteRune(runes[k])
				}
				used += emojiW
				i = end + 1
				continue
			}
		}
		r := runes[i]
		w := 1.0
		if r < 0x80 {
			w = 0.55
		}
		if used+w > budget {
			break
		}
		b.WriteRune(r)
		used += w
		i++
	}
	out := strings.TrimRight(b.String(), ".… ")
	if out == "" {
		return ""
	}
	return out + "… "
}

// pluginFeedInlineTailText renders a ~2-line truncated preview paragraph with
// inline emoji support and an interactive inline tail link (e.g. "阅读全文 ∨"
// or "显示全部 ∨") at the exact end of the paragraph, matching www.zhihu.com.
func (a *app) pluginFeedInlineTailText(c *ui.Context, p *pluginApp, key, linkKey, text, linkLabel string, availW, size, lineHeight float32, onClick func()) {
	truncated := feedTruncateInlinePreview(text, availW, size, 2)
	segs := p.noteSegs(truncated, nil)
	pics := emojiPics{}
	offset := 0
	spans := make([]ui.Span, 0, max(1, len(segs)))
	for _, s := range segs {
		switch s.kind {
		case noteSegEmoji:
			if p.img != nil {
				pics[offset] = p.img.getSized(s.url, emojiEdge)
			}
			spans = append(spans, ui.Span{Text: "\uFFFC", ObjectWidth: size * 1.25, ObjectHeight: size * 1.25, ObjectDescent: size * 0.25})
			offset++
		default:
			spans = append(spans, ui.Span{Text: s.text, Size: size})
			offset += utf8.RuneCountInString(s.text)
		}
	}
	if len(spans) == 0 {
		spans = append(spans, ui.Span{Text: "", Size: size})
	}
	moreClicked := false
	rt := ui.RichText(c.Key(key), spans...).FontSize(size).LineHeight(lineHeight).
		TextColor(pal.strong).Cursor(ui.CursorPointer)
	if len(pics) > 0 {
		rt.DrawObjects(pics.draw)
	}
	rt.Children(func() {
		more := ui.Link(c.Key(linkKey), tl(linkLabel), "").FontSize(size).FontWeight(500).
			DecorationColor(ui.RGBA(0, 0, 0, 0))
		more.TextColor(onOff(more.Hovered(), feedBlueTextColor(), feedLinkColor()))
		if more.Clicked() {
			moreClicked = true
			if onClick != nil {
				onClick()
			}
		}
	})
	if rt.Clicked() && !moreClicked && onClick != nil {
		onClick()
	}
}

func (a *app) pluginFeedCollapsedBody(c *ui.Context, p *pluginApp, key string, card plugin.CatalogCard, author, excerpt string, isPin bool, textW float32) {
	preview := excerpt
	if isPin {
		if preview == "" {
			preview = strings.TrimSpace(card.Title)
		}
	} else if card.ContentKind == plugin.ContentKindList {
		if preview == "" {
			preview = strings.TrimSpace(card.Remarks)
		}
	} else if author != "" && preview != "" {
		preview = author + "：" + preview
	} else if preview == "" {
		preview = pluginFirstNonEmpty(card.Remarks, author)
	}

	isInlineExpand := card.ContentKind != "video" &&
		card.ContentKind != plugin.ContentKindGallery &&
		card.ContentKind != plugin.ContentKindList

	actionLink := func(k string) {
		ui.Row(c).AlignItems(ui.Center).Gap(15).Children(func() {
			switch card.ContentKind {
			case "video":
				btn := ui.ButtonBase(c.Key(k)).FocusRing(false).Label(tl("播放视频 ▶"))
				btn.Children(func() {
					ui.Text(c, tl("播放视频 ▶")).FontSize(17.5).FontWeight(500).TextColor(onOff(btn.Hovered(), feedBlueTextColor(), feedLinkColor())).SingleLine()
				})
				if btn.Clicked() {
					a.pluginOpenCardFor(p, card)
				}
			case plugin.ContentKindGallery:
				btn := ui.ButtonBase(c.Key(k)).FocusRing(false).Label(tl("查看图集"))
				btn.Children(func() {
					ui.Text(c, tl("查看图集")).FontSize(17.5).FontWeight(500).TextColor(onOff(btn.Hovered(), feedBlueTextColor(), feedLinkColor())).SingleLine()
				})
				if btn.Clicked() {
					a.pluginOpenCardFor(p, card)
				}
			case plugin.ContentKindList:
				if card.Remarks != "" && card.Remarks != preview {
					rawText(c, card.Remarks).FontSize(16).TextColor(feedMutedColor()).SingleLine().Shrink(1).MinWidth(0)
				}
				btn := ui.ButtonBase(c.Key(k)).FocusRing(false).Label(tl("进入专栏 ›"))
				btn.Children(func() {
					ui.Text(c, tl("进入专栏 ›")).FontSize(17).FontWeight(500).TextColor(onOff(btn.Hovered(), feedBlueTextColor(), feedLinkColor())).SingleLine()
				})
				if btn.Clicked() {
					a.pluginFeedOpenTitle(p, card)
				}
			}
		})
	}

	renderTextBody := func() {
		if isInlineExpand {
			a.pluginFeedInlineTailText(c, p, key+":preview", key+":more", preview, "阅读全文 ∨", textW, 18.5, 1.68, func() {
				a.pluginFeedToggleExpand(p, card)
			})
			return
		}
		if preview != "" {
			a.pluginRichText(c, p, key+":preview", preview, 18.5, false).LineHeight(1.68).TextColor(pal.text).MaxLines(3)
		}
		actionLink(key + ":more")
	}

	if card.PosterURL != "" {
		ui.Row(c.Key(key)).FillWidth().Gap(20).AlignItems(ui.Start).Children(func() {
			covW, covH := float32(238), float32(131)
			if card.ContentKind == plugin.ContentKindList {
				covW, covH = 110, 110
			}
			covBtn := ui.ButtonBase(c.Key(key + ":cov")).Width(covW).Height(covH).Radius(5).Clip().
				Shrink(0).Background(pal.well).FocusRing(false).Label(rawStr(card.Title))
			covBtn.Children(func() {
				if p.img != nil {
					if bmp := p.img.getSized(card.PosterURL, coverEdge); bmp != nil {
						ui.Image(c, bmp).Absolute().Top(0).Left(0).Right(0).Bottom(0).Fit(ui.Cover).Transition(coverFade)
					}
				}
				if card.ContentKind == "video" {
					ui.Box(c).Absolute().Top(0).Left(0).Right(0).Bottom(0).Center().Background(ui.RGBA(0, 0, 0, 0.22)).Children(func() {
						ui.Box(c).Size(45, 45).Radius(22.5).Center().Background(ui.RGBA(0, 0, 0, 0.56)).Children(func() {
							ui.Icon(c, iconPlay).Size(19, 19).TextColor(white)
						})
					})
				}
			})
			if covBtn.Clicked() {
				switch card.ContentKind {
				case "video", plugin.ContentKindGallery:
					a.pluginOpenCardFor(p, card)
				case plugin.ContentKindList:
					a.pluginFeedOpenTitle(p, card)
				default:
					a.pluginFeedToggleExpand(p, card)
				}
			}

			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(8).Children(renderTextBody)
		})
		return
	}

	ui.Column(c.Key(key)).FillWidth().Gap(8).Children(renderTextBody)
}

func (a *app) pluginFeedExpandedBody(c *ui.Context, p *pluginApp, key string, card plugin.CatalogCard, exp *pluginFeedExpanded, contentW float32, showAuthor bool) {
	author := feedCardAuthor(card)
	headline := feedCardHeadline(card)
	v := p.feedVote(card.ID)
	voteCount := max(int64(0), int64(card.HeatValue)+v.delta)

	ui.Column(c.Key(key)).FillWidth().Gap(feedPx(10)).Children(func() {
		// Author Bio Row: [35x35 Radius(5) Avatar] + bold 18.5px AuthorName + ", headline" + right-aligned "+ 关注"
		if showAuthor && author != "" {
			ui.Row(c.Key(key+":author-row")).FillWidth().Gap(feedPx(10)).AlignItems(ui.Center).Children(func() {
				a.pluginPersonButton(c, p, key+":author", plugin.NoteUser{
					ID:    card.AuthorID,
					Name:  author,
					Token: card.AuthorToken,
				}, func(hovered bool) {
					ui.Row(c).Gap(feedPx(8)).AlignItems(ui.Center).Children(func() {
						a.pluginSquareAvatar(c, p, card.AvatarURL, author, 35, 5)
						rawText(c, author).FontSize(18.5).FontWeight(700).
							TextColor(onOff(hovered, pal.accent, pal.strong)).SingleLine()
						if headline != "" {
							rawText(c, ", "+headline).FontSize(17).TextColor(feedMutedColor()).SingleLine().Shrink(1).MinWidth(0)
						}
					})
				})
				ui.Box(c).Grow(1)
				a.pluginFeedFollowButton(c, p, key+":follow", card)
			})
		}

		// Voters Line: "6182 人赞同了该回答"
		if voteCount > 0 && card.ContentKind != "question" {
			rawText(c, fmt.Sprintf(tl("%s 人赞同了该回答"), feedFormatVoteCount(voteCount))).
				FontSize(17).TextColor(feedMutedColor()).SingleLine()
		}

		switch {
		case exp.loading && exp.chapter == nil:
			ui.Text(c, tl("正在加载正文…")).FontSize(17).TextColor(pal.muted).Padding(10, 0)
		case exp.err != "" && exp.chapter == nil:
			a.pluginErrorBanner(c, key+":err", exp.err, func() {
				a.pluginFeedLoadChapter(p, exp, card.ID, "")
			})
		case exp.chapter != nil:
			a.pluginFeedChapterContent(c, p, key+":ch", exp.chapter, contentW)
		}
	})
}

func (a *app) pluginFeedChapterContent(c *ui.Context, p *pluginApp, key string, ch *plugin.ChapterContent, contentW float32) {
	blockImgs := map[int]plugin.ChapterImage{}
	for _, im := range ch.Images {
		if !im.Inline && im.URL != "" {
			blockImgs[im.Index] = im
		}
	}
	lastTextIdx := -1
	for i := len(ch.Paragraphs) - 1; i >= 0; i-- {
		if _, isImg := blockImgs[i]; isImg {
			continue
		}
		if strings.TrimSpace(strings.ReplaceAll(ch.Paragraphs[i], "\uFFFC", "")) != "" {
			lastTextIdx = i
			break
		}
	}
	maxImgW := max(260, contentW)
	for i, para := range ch.Paragraphs {
		if im, ok := blockImgs[i]; ok {
			imgW := min(maxImgW, float32(700))
			imgH := imgW * 0.56
			if im.Ratio > 0 {
				imgH = min(float32(640), max(float32(150), imgW*float32(im.Ratio)))
			}
			box := ui.Box(c.Key(fmt.Sprintf("%s:img:%d", key, i))).Width(imgW).Height(imgH).
				Radius(7).Clip().Background(pal.well)
			box.Children(func() {
				if p.img != nil {
					if bmp := p.img.getSized(im.URL, 960); bmp != nil {
						ui.Image(c, bmp).Absolute().Top(0).Left(0).Right(0).Bottom(0).Fit(ui.Contain).Transition(coverFade)
					}
				}
			})
			continue
		}
		txt := strings.TrimSpace(strings.ReplaceAll(para, "\uFFFC", ""))
		if txt == "" {
			continue
		}
		if i == lastTextIdx && (strings.HasPrefix(txt, "发布于 ") || strings.HasPrefix(txt, "编辑于 ")) {
			rawText(c, txt).FontSize(16).LineHeight(1.5).TextColor(feedMutedColor()).Padding(5, 0, 0, 0)
			continue
		}
		a.pluginRichText(c, p, fmt.Sprintf("%s:p:%d", key, i), txt, 18.5, true).LineHeight(1.74).TextColor(pal.strong).Selectable()
	}
	if strings.TrimSpace(ch.Notice) != "" {
		ui.Row(c.Key(key+":notice")).FillWidth().Padding(12, 15).Gap(12).Radius(7).AlignItems(ui.Center).
			Background(pal.accent.Alpha(0.08)).Border(1, pal.accent.Alpha(0.22)).Children(func() {
			rawText(c, ch.Notice).FontSize(15.5).TextColor(pal.text).Grow(1).Shrink(1).MinWidth(0)
			if !p.authInfo.SignedIn {
				if ui.Button(c.Key(key+":notice-login"), tl("登录知乎")).Clicked() {
					a.pluginOpenAuth(p)
				}
			}
		})
	}
}

// ---------- Iconic Zhihu Action Bar ----------

func (a *app) pluginFeedActionBar(c *ui.Context, p *pluginApp, key string, card plugin.CatalogCard, exp *pluginFeedExpanded) {
	v := p.feedVote(card.ID)
	voteCount := max(int64(0), int64(card.HeatValue)+v.delta)
	commentN, _ := strconv.Atoi(strings.TrimSpace(card.Score))
	cb := p.feed.comments[card.ID]
	commentsOpen := cb != nil && cb.open

	ui.Row(c.Key(key)).FillWidth().Gap(22).AlignItems(ui.Center).Wrap().Children(func() {
		// Paired upvote + downvote pill buttons (Height 40, Radius 4, rgba(23,114,246,0.10))
		ui.Row(c.Key(key + ":vote-pair")).Gap(5).AlignItems(ui.Center).Children(func() {
			upLbl := tl("赞同")
			if v.voted {
				upLbl = tl("已赞同")
			}
			if voteCount > 0 {
				upLbl += " " + feedFormatVoteCount(voteCount)
			}
			upBtn := ui.ButtonBase(c.Key(key + ":up")).Height(40).PaddingX(15).Gap(6).Radius(4).
				AlignItems(ui.Center).FocusRing(false).Label(rawStr(upLbl))
			upTint := onOff(pal.dark, float32(0.16), 0.10)
			upHoverTint := onOff(pal.dark, float32(0.24), 0.16)
			upBg := onOff(v.voted, pal.accent, onOff(upBtn.Hovered(), pal.accent.Alpha(upHoverTint), pal.accent.Alpha(upTint)))
			upFg := onOff(v.voted, white, feedBlueTextColor())
			upBtn.Background(upBg).Children(func() {
				ui.Icon(c, iconVoteUp).Size(13.5, 13.5).TextColor(upFg)
				rawText(c, upLbl).FontSize(17).FontWeight(600).TextColor(upFg).SingleLine()
			})
			if upBtn.Clicked() {
				a.pluginFeedToggleVote(p, card.ID, true)
			}

			downBtn := ui.ButtonBase(c.Key(key+":down")).Size(38, 40).Radius(4).Center().
				FocusRing(false).Label(tl("反对"))
			downBg := onOff(v.downvoted, pal.accent, onOff(downBtn.Hovered(), pal.accent.Alpha(upHoverTint), pal.accent.Alpha(upTint)))
			downFg := onOff(v.downvoted, white, feedBlueTextColor())
			downBtn.Background(downBg).Children(func() {
				ui.Icon(c, iconVoteDown).Size(13.5, 13.5).TextColor(downFg)
			})
			if downBtn.Clicked() {
				a.pluginFeedToggleVote(p, card.ID, false)
			}
		})

		// Comment / Answer count button (toggles to 收起评论 when open)
		isQuestion := card.ContentKind == "question"
		var cmtText string
		switch {
		case !isQuestion && commentsOpen:
			cmtText = tl("收起评论")
		case isQuestion && commentN > 0:
			cmtText = fmt.Sprintf(tl("%d 条回答"), commentN)
		case isQuestion:
			cmtText = tl("查看回答")
		case commentN > 0:
			cmtText = fmt.Sprintf(tl("%d 条评论"), commentN)
		default:
			cmtText = tl("添加评论")
		}
		cmtBtn := ui.ButtonBase(c.Key(key + ":cm")).Height(38).PaddingX(3).Gap(6).Radius(5).
			AlignItems(ui.Center).FocusRing(false).Label(rawStr(cmtText))
		cmtFg := onOff(commentsOpen, feedMutedColor(), onOff(cmtBtn.Hovered(), pal.text, feedMutedColor()))
		cmtBtn.Children(func() {
			ui.Icon(c, iconComment).Size(17.5, 17.5).TextColor(cmtFg)
			rawText(c, cmtText).FontSize(17).TextColor(cmtFg).SingleLine()
		})
		if cmtBtn.Clicked() {
			if isQuestion {
				a.pluginFeedOpenQuestion(p, pluginFirstNonEmpty(card.WorkID, card.ID), card)
			} else {
				box := p.feedCommentBox(card.ID)
				box.open = !box.open
				if box.open && !box.cm.loaded && !box.cm.loading {
					a.pluginLoadComments(p, box.cm, true)
				}
			}
		}

		// Collect (★ 收藏)
		colLbl := onOff(v.collected, "已收藏", "收藏")
		colBtn := ui.ButtonBase(c.Key(key + ":col")).Height(38).PaddingX(3).Gap(6).Radius(5).
			AlignItems(ui.Center).FocusRing(false).Label(tl(colLbl))
		colFg := onOff(v.collected, pal.accent, onOff(colBtn.Hovered(), pal.text, feedMutedColor()))
		colBtn.Children(func() {
			ui.Icon(c, iconStar).Size(17.5, 17.5).TextColor(colFg)
			ui.Text(c, tl(colLbl)).FontSize(17).TextColor(colFg).SingleLine()
		})
		if colBtn.Clicked() {
			a.pluginFeedToggleCollect(p, card.ID)
		}

		// Immersive full-screen reader
		if pluginReaderOf(p) != nil && card.ContentKind != "video" && card.ContentKind != plugin.ContentKindGallery && card.ContentKind != plugin.ContentKindList {
			rdBtn := ui.ButtonBase(c.Key(key + ":reader")).Height(38).PaddingX(3).Gap(6).Radius(5).
				AlignItems(ui.Center).FocusRing(false).Label(tl("沉浸阅读"))
			rdFg := onOff(rdBtn.Hovered(), pal.accent, feedMutedColor())
			rdBtn.Children(func() {
				ui.Icon(c, iconBookOpen).Size(17.5, 17.5).TextColor(rdFg)
				ui.Text(c, tl("沉浸阅读")).FontSize(17).TextColor(rdFg).SingleLine()
			})
			if rdBtn.Clicked() {
				a.pluginOpenReaderWork(p, card)
			}
		}

		// Right-aligned 收起 ∧ when expanded (matching zhihu.com 03-ego-expanded.png)
		if exp != nil && exp.open {
			ui.Box(c).Grow(1)
			colBtn := ui.ButtonBase(c.Key(key + ":collapse")).Height(38).PaddingX(8).Radius(5).
				AlignItems(ui.Center).FocusRing(false).Label(tl("收起 ∧"))
			if colBtn.Hovered() {
				colBtn.Background(pal.hover)
			}
			colBtn.Children(func() {
				ui.Text(c, tl("收起 ∧")).FontSize(17).FontWeight(500).
					TextColor(onOff(colBtn.Hovered(), pal.accent, feedMutedColor())).SingleLine()
			})
			if colBtn.Clicked() {
				exp.open = false
			}
		}
	})
}

// ---------- Inline Bordered Zhihu Comments Panel ----------

func (a *app) pluginFeedInlineComments(c *ui.Context, p *pluginApp, key string, box *pluginFeedCommentBox, countHint int) {
	cm := box.cm
	if cm == nil {
		return
	}
	a.pluginEnsureEmojis(p)
	if !cm.loaded && !cm.loading && cm.err == "" {
		a.pluginLoadComments(p, cm, !box.sortLatest)
	}
	ui.Column(c.Key(key)).FillWidth().Margin(6, 0, 0, 0).Gap(14).Children(func() {
		// Top Composer Row OUTSIDE the bordered comment list card (matching Zhihu Web)
		if _, ok := p.commentsPoster(); ok {
			a.pluginFeedCommentComposer(c, p, key+":post", cm)
		}

		// Bordered N 条评论 list card below composer
		panelBg := onOff(pal.dark, pal.well.Alpha(0.45), pal.raised)
		displayCount := max(countHint, len(cm.items))
		headTitle := tl("评论")
		if displayCount > 0 {
			headTitle = fmt.Sprintf(tl("%d 条评论"), displayCount)
		}
		ui.Column(c.Key(key+":list")).FillWidth().Radius(6).
			Background(panelBg).Border(1, pal.cardBorder).Children(func() {
			// Header bar: "27 条评论" on left, segmented [ 默认 | 最新 ] + close × on right
			ui.Row(c.Key(key+":head")).FillWidth().Padding(16, 24).Gap(12).AlignItems(ui.Center).Children(func() {
				rawText(c, headTitle).FontSize(18.5).FontWeight(700).TextColor(pal.strong).Grow(1)
				if cm.loading && len(cm.items) == 0 {
					ui.Text(c, tl("载入中…")).FontSize(15.5).TextColor(pal.muted)
				}
				segBg := onOff(pal.dark, pal.well, ui.Hex("#F6F6F6"))
				ui.Row(c.Key(key+":sort")).Height(36).Padding(3).Gap(2).Radius(6).
					AlignItems(ui.Center).Background(segBg).Children(func() {
					sortOpt := func(id, lbl string, latest bool) {
						active := box.sortLatest == latest
						b := ui.ButtonBase(c.Key(key+":sort:"+id)).Height(30).PaddingX(14).Radius(4).
							Center().FocusRing(false).Label(tl(lbl))
						if active {
							b.Background(onOff(pal.dark, pal.raised, white)).
								Shadow(0, 1, 3, 0, ui.RGBA(0, 0, 0, 0.08))
						}
						b.Children(func() {
							ui.Text(c, tl(lbl)).FontSize(15.5).FontWeight(onOff(active, 600, 400)).
								TextColor(onOff(active, pal.strong, onOff(b.Hovered(), pal.strong, feedMutedColor()))).SingleLine()
						})
						if b.Clicked() && box.sortLatest != latest {
							box.sortLatest = latest
							if cm.cancel != nil {
								cm.cancel()
								cm.cancel = nil
							}
							cm.loading = false
							cm.items = nil
							cm.loaded = false
							cm.err = ""
							cm.hasMore = false
							cm.expanded = map[string]*pluginReplyState{}
							cm.cursor = onOff(box.sortLatest, "order:ts", "")
							a.pluginLoadComments(p, cm, false)
						}
					}
					sortOpt("score", "默认", false)
					sortOpt("ts", "最新", true)
				})
				if iconButton(c.Key(key+":close"), iconClose, 16, pal.muted, "关闭评论").Clicked() {
					box.open = false
				}
			})
			ui.Box(c).Height(1).FillWidth().Background(pal.hairline)

			if cm.err != "" && len(cm.items) == 0 {
				ui.Column(c).FillWidth().Padding(18, 24).Children(func() {
					a.pluginErrorBanner(c, key+":err", cm.err, func() {
						cm.cursor = onOff(box.sortLatest, "order:ts", "")
						a.pluginLoadComments(p, cm, false)
					})
				})
			} else if cm.loaded && len(cm.items) == 0 && cm.err == "" {
				ui.Row(c).FillWidth().Padding(20, 24).Children(func() {
					ui.Text(c, tl("还没有评论，来抢沙发")).FontSize(17).TextColor(pal.muted)
				})
			}

			for idx, it := range cm.items {
				if idx > 0 {
					ui.Box(c).Height(1).Background(pal.hairline).Margin(0, 24, 0, 76)
				}
				item := it
				a.pluginFeedCommentItem(c, p, key+":"+item.ID, cm, item)
			}

			if cm.hasMore {
				ui.Row(c).FillWidth().Padding(8, 24, 18, 24).AlignItems(ui.Center).Children(func() {
					lbl := onOff(cm.loading, "载入中…", "展开更多评论")
					moreBtn := ui.ButtonBase(c.Key(key + ":more")).Height(38).PaddingX(12).Radius(5).
						AlignItems(ui.Center).FocusRing(false).Disabled(cm.loading).Label(tl(lbl))
					moreBtn.Children(func() {
						ui.Text(c, tl(lbl)).FontSize(16.5).FontWeight(500).TextColor(onOff(moreBtn.Hovered(), feedBlueTextColor(), feedLinkColor()))
					})
					if moreBtn.Clicked() {
						a.pluginLoadComments(p, cm, false)
					}
				})
			}
		})
	})
}

func (a *app) pluginFeedAuthorBadge(c *ui.Context) {
	ui.Box(c).Height(22).PaddingX(7).Radius(4).Center().Shrink(0).
		Background(onOff(pal.dark, pal.well, ui.Hex("#F1F2F5"))).Children(func() {
		ui.Text(c, tl("作者")).FontSize(14).FontWeight(500).TextColor(feedMutedColor()).SingleLine()
	})
}

func (a *app) pluginFeedCommentFooter(c *ui.Context, p *pluginApp, cm *pluginComments, key string, it plugin.CommentItem, fontSize, iconSize float32) {
	liked, likeCount := feedCommentLikeState(p, it.ID, it.Liked, it.LikeCount)
	meta := it.TimeText
	if it.Location != "" {
		if meta != "" {
			meta += " · "
		}
		meta += it.Location
	}

	ui.Row(c.Key(key+":foot")).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Row(c).Gap(0).AlignItems(ui.Center).Shrink(1).MinWidth(0).Children(func() {
			if meta != "" {
				rawText(c, meta).FontSize(fontSize).TextColor(feedMutedColor()).SingleLine()
			}
			if it.Pinned {
				if meta != "" {
					rawText(c, " · ").FontSize(fontSize).TextColor(feedMutedColor()).SingleLine()
				}
				ui.Text(c, tl("作者置顶")).FontSize(fontSize).TextColor(feedMutedColor()).SingleLine()
			}
		})
		ui.Box(c).Grow(1)
		ui.Row(c).Gap(20).AlignItems(ui.Center).Shrink(0).Children(func() {
			if _, ok := p.commentsPoster(); ok {
				rep := ui.ButtonBase(c.Key(key + ":rep")).Row().Gap(5).AlignItems(ui.Center).
					FocusRing(false).Label(tl("回复"))
				repFg := onOff(rep.Hovered(), pal.accent, feedMutedColor())
				rep.Children(func() {
					ui.Icon(c, iconComment).Size(iconSize, iconSize).TextColor(repFg)
					ui.Text(c, tl("回复")).FontSize(fontSize).TextColor(repFg).SingleLine()
				})
				if rep.Clicked() {
					cm.replyTo = it.ID
					cm.replyName = it.Author
					cm.wantFocus = true
				}
			}

			likeLbl := tl("赞")
			if likeCount > 0 {
				likeLbl = feedFormatVoteCount(likeCount)
			}
			likeBtn := ui.ButtonBase(c.Key(key + ":like")).Row().Gap(5).AlignItems(ui.Center).
				FocusRing(false).Label(rawStr(likeLbl))
			likeFg := onOff(liked, ui.Hex("#F1403C"), onOff(likeBtn.Hovered(), pal.strong, feedMutedColor()))
			likeBtn.Children(func() {
				ui.Icon(c, iconHeartFill).Size(iconSize, iconSize).TextColor(likeFg)
				rawText(c, likeLbl).FontSize(fontSize).TextColor(likeFg).SingleLine()
			})
			if likeBtn.Clicked() {
				a.pluginFeedToggleCommentLike(p, it.ID, it.Liked)
			}
		})
	})
}

func (a *app) pluginFeedReplyItem(c *ui.Context, p *pluginApp, cm *pluginComments, key string, r plugin.CommentReplyItem) {
	who := plugin.NoteUser{ID: r.AuthorID, Name: r.Author, Token: r.AuthorToken}
	ui.Row(c.Key(key)).FillWidth().Gap(10).AlignItems(ui.Start).Children(func() {
		a.pluginPersonButton(c, p, key+":av", who, func(bool) {
			a.pluginSquareAvatar(c, p, r.Avatar, r.Author, 32, 5)
		})
		ui.Column(c).Gap(6).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
				a.pluginPersonButton(c, p, key+":name", who, func(hovered bool) {
					rawText(c, r.Author).FontSize(18).FontWeight(700).
						TextColor(onOff(hovered, pal.accent, pal.strong)).SingleLine()
				})
				if r.IsAuthor {
					a.pluginFeedAuthorBadge(c)
				}
				if r.ReplyTo != "" {
					ui.Text(c, tl("回复")).FontSize(16.5).TextColor(feedMutedColor()).SingleLine()
					rawText(c, r.ReplyTo).FontSize(18).FontWeight(700).TextColor(pal.strong).SingleLine()
				}
			})
			a.pluginRichText(c, p, key+":txt", r.Text, 18.5, true).LineHeight(1.66).TextColor(pal.strong).Selectable()
			a.pluginNoteCommentPics(c, p, key, r.CommentItem)
			a.pluginFeedCommentFooter(c, p, cm, key, r.CommentItem, 15.5, 16)
		})
	})
}

func (a *app) pluginFeedCommentItem(c *ui.Context, p *pluginApp, key string, cm *pluginComments, it plugin.CommentItem) {
	who := plugin.NoteUser{ID: it.AuthorID, Name: it.Author, Token: it.AuthorToken}
	ui.Column(c.Key(key)).FillWidth().Padding(18, 24).Gap(8).Children(func() {
		ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Start).Children(func() {
			a.pluginPersonButton(c, p, key+":av", who, func(bool) {
				a.pluginSquareAvatar(c, p, it.Avatar, it.Author, 40, 6)
			})
			ui.Column(c).Gap(6).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					a.pluginPersonButton(c, p, key+":name", who, func(hovered bool) {
						rawText(c, it.Author).FontSize(18.5).FontWeight(700).
							TextColor(onOff(hovered, pal.accent, pal.strong)).SingleLine()
					})
					if it.IsAuthor {
						a.pluginFeedAuthorBadge(c)
					}
				})
				a.pluginRichText(c, p, key+":txt", it.Text, 18.5, true).LineHeight(1.68).TextColor(pal.strong).Selectable()
				a.pluginNoteCommentPics(c, p, key, it)
				a.pluginFeedCommentFooter(c, p, cm, key, it, 16, 17)

				// Nested replies (pre-expanded + lazy expansion)
				rs := cm.expanded[it.ID]
				if rs != nil {
					a.pluginReplyBlock(c, p, cm, it, rs)
				} else if len(it.Replies) > 0 || it.ReplyCount > 0 {
					ui.Column(c.Key(key+":pre-reps")).FillWidth().Gap(14).Margin(10, 0, 0, 0).Children(func() {
						for _, rep := range it.Replies {
							a.pluginFeedReplyItem(c, p, cm, key+":pr:"+rep.ID, rep)
						}
						if it.ReplyCount > int64(len(it.Replies)) || it.ReplyHasMore {
							a.pluginReplyBlock(c, p, cm, it, nil)
						}
					})
				}
			})
		})
	})
}

func (a *app) pluginFeedCommentComposer(c *ui.Context, p *pluginApp, key string, cm *pluginComments) {
	ui.Column(c.Key(key)).FillWidth().Gap(8).Children(func() {
		if cm.replyTo != "" {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, tl("回复 @"+cm.replyName)).FontSize(15.5).FontWeight(600).TextColor(pal.accent).Grow(1)
				if iconButton(c.Key(key+":cancel"), iconClose, 14, pal.muted, "取消回复").Clicked() {
					cm.replyTo = ""
					cm.replyName = ""
				}
			})
		}
		var emojiBtn ui.Element
		hasEmojis := len(p.wf.emojis) > 0
		ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
			a.pluginSquareAvatar(c, p, "", pluginFirstNonEmpty(p.authInfo.Nickname, tl("知")), 46, 6)
			focused := c.Focused(cm.inputBox)
			ui.Row(c.Key(key+":box")).Grow(1).MinWidth(0).Height(48).Radius(6).
				Padding(0, 8, 0, 16).Gap(8).AlignItems(ui.Center).
				Background(pal.raised).
				Border(1, onOff(focused, pal.accent.Alpha(0.65), pal.cardBorder)).Children(func() {
				ph := "理性发言，友善互动"
				if cm.replyTo != "" {
					ph = "写下回复内容…"
				}
				in := ui.TextInputBase(c.Key(key+":in"), &cm.draft).Bind(&cm.inputBox).Grow(1).MinWidth(0).
					Placeholder(tl(ph)).FontSize(18).Label(tl("评论输入框"))
				if cm.wantFocus {
					in.Focus()
					cm.wantFocus = false
				}
				if in.Submitted() {
					a.pluginPostComment(p, cm)
				}
				if hasEmojis {
					eb := ui.ButtonBase(c.Key(key+":emoji")).Size(38, 38).Radius(6).Center().
						FocusRing(false).Label(tl("选择表情"))
					emojiBtn = eb
					if cm.emojiOpen || eb.Hovered() {
						eb.Background(pal.hover)
					}
					eb.Children(func() {
						ui.Icon(c, iconSmile).Size(20, 20).TextColor(onOff(cm.emojiOpen || eb.Hovered(), pal.accent, feedMutedColor()))
					})
					if eb.Clicked() {
						cm.emojiOpen = !cm.emojiOpen
					}
				}
				disabled := cm.sending || strings.TrimSpace(cm.draft) == ""
				sendBtn := ui.ButtonBase(c.Key(key + ":send")).Height(36).PaddingX(16).Radius(5).Center().
					FocusRing(false).Disabled(disabled).Label(tl("发布"))
				sendBtn.Background(onOff(disabled, pal.accent.Alpha(0.35), onOff(sendBtn.Hovered(), pal.accent.Alpha(0.88), pal.accent)))
				sendBtn.Children(func() {
					ui.Text(c, tl(onOff(cm.sending, "…", "发布"))).FontSize(16.5).FontWeight(600).TextColor(white).SingleLine()
				})
				if sendBtn.Clicked() {
					a.pluginPostComment(p, cm)
				}
			})
		})
		if cm.emojiOpen && hasEmojis {
			keys := make([]string, 0, len(p.wf.emojis))
			for k := range p.wf.emojis {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			ui.PopoverBase(c.Key(key+":emoji-pop"), emojiBtn, &cm.emojiOpen, func(panel ui.Element) {
				panel.AttachTo(emojiBtn, ui.AnchorTop, ui.AnchorBottom).Margin(8, 0, 8, 0).
					Width(316).Height(260).Padding(10).Radius(10).
					Background(pal.raised).Border(1, pal.cardBorder).Shadow(0, 8, 24, 0, ui.RGBA(0, 0, 0, 0.16)).Label(tl("常用表情"))
				ui.Scroll(c.Key(key + ":emoji-scroll")).Fill().Children(func() {
					const cols = 7
					ui.Column(c).Gap(4).Children(func() {
						for rowStart := 0; rowStart < len(keys); rowStart += cols {
							end := min(rowStart+cols, len(keys))
							ui.Row(c.Key(rowStart)).Gap(4).AlignItems(ui.Center).Children(func() {
								for _, name := range keys[rowStart:end] {
									n := name
									u := p.wf.emojis[n]
									cell := ui.ButtonBase(c.Key(key+":em:"+n)).Size(38, 38).Radius(7).Center().
										FocusRing(false).Label(rawStr(n))
									if cell.Hovered() {
										cell.Background(pal.hover)
									}
									cell.Children(func() {
										if p.img != nil {
											if bmp := p.img.getSized(u, emojiEdge); bmp != nil {
												ui.Image(c, bmp).Size(26, 26)
												return
											}
										}
										rawText(c, strings.Trim(n, "[]")).FontSize(10).TextColor(pal.muted).SingleLine()
									})
									if cell.Clicked() {
										cm.draft += n
										cm.wantFocus = true
									}
								}
							})
						}
					})
				})
			})
		}
		if cm.postErr != "" {
			rawText(c, cm.postErr).FontSize(15).TextColor(pal.danger)
		}
	})
}

// ---------- 热榜 Tab (zhihu.com/hot) ----------

func (a *app) pluginFeedHotRow(c *ui.Context, p *pluginApp, key string, rank int, card plugin.CatalogCard, mainW float32) {
	title := pluginFirstNonEmpty(card.Title, card.ID)
	exp := p.feedExpanded(card.ID)
	rankColor := onOff(rank <= 3, feedRankTopColor(), feedRankRestColor())
	rankSize := onOff(rank <= 3, float32(23.5), 21)

	ui.Column(c.Key(key)).FillWidth().Padding(20, 25).Gap(feedPx(10)).Children(func() {
		ui.Row(c.Key(key + ":row")).FillWidth().Gap(15).AlignItems(ui.Start).Children(func() {
			ui.Box(c).Width(42).Shrink(0).Padding(3, 0, 0, 0).Center().Children(func() {
				rawText(c, strconv.Itoa(rank)).FontSize(rankSize).FontWeight(700).TextColor(rankColor).SingleLine()
			})

			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(8).Children(func() {
				titleBtn := ui.ButtonBase(c.Key(key + ":title")).FillWidth().Justify(ui.Start).
					FocusRing(false).Label(rawStr(title))
				titleBtn.Children(func() {
					rawText(c, title).FontSize(22.5).FontWeight(700).LineHeight(1.42).MaxLines(2).
						TextColor(onOff(titleBtn.Hovered(), feedLinkColor(), pal.strong))
				})
				if titleBtn.Clicked() {
					a.pluginFeedOpenTitle(p, card)
				}

				if desc := strings.TrimSpace(card.Description); desc != "" && !exp.open {
					rawText(c, desc).FontSize(18).LineHeight(1.55).TextColor(pal.text).MaxLines(2)
				}

				ui.Row(c).Gap(20).AlignItems(ui.Center).Wrap().Children(func() {
					if card.Remarks != "" {
						ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
							ui.Icon(c, iconFlame).Size(17.5, 17.5).TextColor(feedMutedColor())
							rawText(c, card.Remarks).FontSize(17).TextColor(feedMutedColor()).SingleLine()
						})
					}

					expLbl := onOff(exp.open, "收起 ∧", "阅读全文 ∨")
					expBtn := ui.ButtonBase(c.Key(key + ":exp-btn")).FocusRing(false).Label(tl(expLbl))
					expBtn.Children(func() {
						ui.Text(c, tl(expLbl)).FontSize(17).FontWeight(500).
							TextColor(onOff(expBtn.Hovered(), pal.accent, feedMutedColor())).SingleLine()
					})
					if expBtn.Clicked() {
						a.pluginFeedToggleExpand(p, card)
					}

					qBtn := ui.ButtonBase(c.Key(key + ":open-q")).FocusRing(false).Label(tl("查看问题 ›"))
					qBtn.Children(func() {
						ui.Text(c, tl("查看问题 ›")).FontSize(17).TextColor(onOff(qBtn.Hovered(), pal.accent, feedMutedColor())).SingleLine()
					})
					if qBtn.Clicked() {
						a.pluginFeedOpenQuestion(p, pluginFirstNonEmpty(card.WorkID, card.ID), card)
					}

					if pluginReaderOf(p) != nil {
						rdBtn := ui.ButtonBase(c.Key(key + ":reader")).FocusRing(false).Label(tl("沉浸阅读"))
						rdBtn.Children(func() {
							ui.Text(c, tl("沉浸阅读")).FontSize(17).TextColor(onOff(rdBtn.Hovered(), pal.accent, feedMutedColor())).SingleLine()
						})
						if rdBtn.Clicked() {
							a.pluginOpenReaderWork(p, card)
						}
					}
				})
			})

			if card.PosterURL != "" {
				thumbBtn := ui.ButtonBase(c.Key(key + ":thumb")).Width(238).Height(131).Radius(5).Clip().
					Shrink(0).Background(pal.well).FocusRing(false).Label(rawStr(title))
				thumbBtn.Children(func() {
					if p.img != nil {
						if bmp := p.img.getSized(card.PosterURL, coverEdge); bmp != nil {
							ui.Image(c, bmp).Absolute().Top(0).Left(0).Right(0).Bottom(0).Fit(ui.Cover).Transition(coverFade)
						}
					}
				})
				if thumbBtn.Clicked() {
					a.pluginFeedOpenTitle(p, card)
				}
			}
		})

		if exp.open {
			ui.Column(c.Key(key+":exp-wrap")).FillWidth().Padding(5, 0, 0, 57).Children(func() {
				a.pluginFeedExpandedBody(c, p, key+":exp", card, exp, mainW-107, true)
			})
		}
	})
}

// ---------- In-Feed Question Detail Page ----------

func (a *app) pluginFeedQuestionView(c *ui.Context, p *pluginApp, pg *pluginPage) {
	fq := pg.feedQ
	if fq == nil {
		return
	}
	prefix := "pl-" + p.id + "-feedq:" + fq.qid
	var followersText, visitsText string
	totalAns := len(fq.episodes)
	if fq.detail != nil {
		followersText, visitsText = feedParseQuestionStats(fq.detail.EpisodeProgressText)
		if fq.detail.TotalEpisodeCount > totalAns {
			totalAns = fq.detail.TotalEpisodeCount
		}
	}

	a.pluginFeedCanvas(c, p, prefix+"-scroll", &fq.scroll, func(mainW float32) {
		// Question Header Card (06-ego-question-top.png)
		ui.Column(c.Key(prefix+"-head")).FillWidth().Padding(25, 30).Gap(15).Radius(5).
			Background(pal.raised).Border(1, pal.cardBorder).Children(func() {
			ui.Row(c.Key(prefix+":head-top")).FillWidth().Gap(20).AlignItems(ui.Start).Children(func() {
				ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(12).Children(func() {
					// Light-blue Topic Pills
					if len(fq.card.Genres) > 0 {
						ui.Row(c.Key(prefix + ":topics")).Gap(10).Wrap().Children(func() {
							for idx, topic := range fq.card.Genres {
								tp := strings.TrimSpace(topic)
								if tp == "" {
									continue
								}
								pill := ui.ButtonBase(c.Key(fmt.Sprintf("%s:tp:%d", prefix, idx))).
									Height(34).PaddingX(15).Radius(17).Center().FocusRing(false).Label(rawStr(tp))
								pill.Background(onOff(pill.Hovered(), pal.accent.Alpha(0.18), feedTopicBgColor()))
								pill.Children(func() {
									rawText(c, tp).FontSize(16).FontWeight(500).TextColor(feedBlueTextColor()).SingleLine()
								})
								if pill.Clicked() {
									a.pluginSearchFor(p, tp)
								}
							}
						})
					}
					// 27px bold Question Title
					rawText(c, pluginFirstNonEmpty(fq.card.Title, fq.qid)).FontSize(27).FontWeight(700).
						LineHeight(1.4).TextColor(pal.strong)
				})

				// Two-column 关注者 / 被浏览 NumberBoard on right
				if followersText != "" || visitsText != "" {
					ui.Row(c.Key(prefix+":stats")).Shrink(0).Gap(18).AlignItems(ui.Center).Padding(5, 0, 0, 0).Children(func() {
						if followersText != "" {
							ui.Column(c).AlignItems(ui.Center).Gap(4).Children(func() {
								ui.Text(c, tl("关注者")).FontSize(16).TextColor(feedMutedColor()).SingleLine()
								rawText(c, followersText).FontSize(22).FontWeight(700).TextColor(pal.strong).SingleLine()
							})
						}
						if followersText != "" && visitsText != "" {
							ui.Box(c).Width(1).Height(42).Background(pal.hairline)
						}
						if visitsText != "" {
							ui.Column(c).AlignItems(ui.Center).Gap(4).Children(func() {
								ui.Text(c, tl("被浏览")).FontSize(16).TextColor(feedMutedColor()).SingleLine()
								rawText(c, visitsText).FontSize(22).FontWeight(700).TextColor(pal.strong).SingleLine()
							})
						}
					})
				}
			})

			// Expandable Question Description (… 显示全部 ∨)
			if desc := strings.TrimSpace(fq.card.Description); desc != "" {
				longDesc := len([]rune(desc)) > 90
				if longDesc && !fq.descExpanded {
					a.pluginFeedInlineTailText(c, p, prefix+":desc-preview", prefix+":desc-more", desc, "显示全部 ∨", max(float32(240), mainW-60), 18.5, 1.68, func() {
						fq.descExpanded = true
					})
				} else {
					rawText(c, desc).FontSize(18.5).LineHeight(1.68).TextColor(pal.strong).Selectable()
					if longDesc {
						ui.Row(c).AlignItems(ui.Center).Children(func() {
							colBtn := ui.ButtonBase(c.Key(prefix + ":desc-less")).FocusRing(false).Label(tl("收起 ∧"))
							colBtn.Children(func() {
								ui.Text(c, tl("收起 ∧")).FontSize(17).FontWeight(500).
									TextColor(onOff(colBtn.Hovered(), pal.accent, feedMutedColor())).SingleLine()
							})
							if colBtn.Clicked() {
								fq.descExpanded = false
							}
						})
					}
				}
			}

			// Action bar: 全屏阅读模式, 查看评论, 返回列表
			ui.Row(c).Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
				if pluginReaderOf(p) != nil {
					rdBtn := ui.ButtonBase(c.Key(prefix + ":reader")).Height(42).PaddingX(20).Radius(5).Gap(7).
						AlignItems(ui.Center).FocusRing(false).Label(tl("全屏阅读模式"))
					rdBtn.Background(onOff(rdBtn.Hovered(), pal.accent.Alpha(0.88), pal.accent))
					rdBtn.Children(func() {
						ui.Icon(c, iconBookOpen).Size(17.5, 17.5).TextColor(white)
						ui.Text(c, tl("全屏阅读模式")).FontSize(16).FontWeight(600).TextColor(white).SingleLine()
					})
					if rdBtn.Clicked() {
						a.pluginOpenReaderWork(p, fq.card)
					}
				}

				if p.hasCap(plugin.CapComments) {
					qcb := p.feed.comments[fq.qid]
					qOpen := qcb != nil && qcb.open
					cmLbl := onOff(qOpen, "收起评论", "查看评论")
					cmBtn := ui.ButtonBase(c.Key(prefix+":q-cm")).Height(42).PaddingX(15).Radius(5).Gap(6).
						AlignItems(ui.Center).FocusRing(false).Label(tl(cmLbl)).Border(1, pal.cardBorder)
					if cmBtn.Hovered() {
						cmBtn.Background(pal.hover)
					}
					cmFg := onOff(qOpen, pal.accent, feedMutedColor())
					cmBtn.Children(func() {
						ui.Icon(c, iconComment).Size(17.5, 17.5).TextColor(cmFg)
						ui.Text(c, tl(cmLbl)).FontSize(16).TextColor(cmFg).SingleLine()
					})
					if cmBtn.Clicked() {
						box := p.feedCommentBox(fq.qid)
						box.open = !box.open
						if box.open && !box.cm.loaded && !box.cm.loading {
							a.pluginLoadComments(p, box.cm, true)
						}
					}
				}

				ui.Box(c).Grow(1)
				backBtn := ui.ButtonBase(c.Key(prefix+":back")).Height(42).PaddingX(18).Radius(5).Center().
					FocusRing(false).Label(tl("返回列表")).Border(1, pal.cardBorder)
				if backBtn.Hovered() {
					backBtn.Background(pal.hover)
				}
				backBtn.Children(func() {
					ui.Text(c, tl("返回列表")).FontSize(16).TextColor(pal.text).SingleLine()
				})
				if backBtn.Clicked() {
					a.pluginPopFor(p)
				}
			})

			if qcb := p.feed.comments[fq.qid]; qcb != nil && qcb.open {
				qCommentN, _ := strconv.Atoi(strings.TrimSpace(fq.card.Score))
				a.pluginFeedInlineComments(c, p, prefix+":q-cm-box", qcb, qCommentN)
			}
		})

		if fq.loading && len(fq.episodes) == 0 {
			a.pluginFeedEmptySheet(c, prefix+":loading", "正在加载内容…")
			return
		}
		if fq.err != "" && len(fq.episodes) == 0 {
			a.pluginErrorBanner(c, prefix+":err", fq.err, func() { a.pluginFeedLoadQuestion(p, fq) })
			return
		}

		// Guest fallback card when only guest summary episode is available.
		if len(fq.episodes) == 1 && strings.HasPrefix(fq.episodes[0].ID, "guest:") {
			ui.Column(c.Key(prefix+"-guest")).FillWidth().Padding(30, 30).Gap(18).Radius(5).
				Background(pal.raised).Border(1, pal.cardBorder).Children(func() {
				if fq.card.Description != "" {
					rawText(c, fq.card.Description).FontSize(18.5).LineHeight(1.72).TextColor(pal.text)
				}
				ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
					loginBtn := ui.ButtonBase(c.Key(prefix + ":guest-login")).Height(44).PaddingX(22).Radius(5).
						Center().FocusRing(false).Label(tl("登录知乎查看全部回答"))
					loginBtn.Background(onOff(loginBtn.Hovered(), pal.accent.Alpha(0.88), pal.accent))
					loginBtn.Children(func() {
						ui.Text(c, tl("登录知乎查看全部回答")).FontSize(17).FontWeight(600).TextColor(white).SingleLine()
					})
					if loginBtn.Clicked() {
						a.pluginOpenAuth(p)
					}
				})
			})
			return
		}

		// White "N 个回答" / "默认排序" header + Stream of Full Answer Cards (07-ego-question-comments.png)
		ui.Column(c.Key(prefix+"-answers")).FillWidth().Radius(5).Background(pal.raised).
			Border(1, pal.cardBorder).Children(func() {
			if totalAns > 0 {
				ui.Row(c.Key(prefix+":ans-head")).FillWidth().Padding(18, 25).AlignItems(ui.Center).Children(func() {
					rawText(c, fmt.Sprintf(tl("%d 个回答"), totalAns)).FontSize(19).FontWeight(700).TextColor(pal.strong).Grow(1)
					ui.Text(c, tl("默认排序")).FontSize(16.5).TextColor(feedMutedColor()).SingleLine()
				})
				ui.Box(c).Height(1).FillWidth().Background(pal.hairline)
			}

			for i, ep := range fq.episodes {
				episode := ep
				if i > 0 {
					ui.Box(c).Height(1).FillWidth().Background(pal.hairline)
				}
				exp := fq.answers[episode.ID]
				epAuthor, epVotes := feedParseEpisodeAuthor(pluginEpisodeLabel(episode, i))
				ansCard := plugin.CatalogCard{
					ID:          episode.ID,
					WorkID:      fq.qid,
					Title:       fq.card.Title,
					ContentKind: "answer",
					Remarks:     episode.Title,
					HeatValue:   float64(epVotes),
				}
				if epAuthor != "" {
					ansCard.Actors = []string{epAuthor}
				}
				ui.Column(c.Key(fmt.Sprintf("%s-ans:%d:%s", prefix, i, episode.ID))).FillWidth().Padding(feedPx(18), feedPx(20)).Gap(feedPx(10)).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(feedPx(10)).Children(func() {
						a.pluginSquareAvatar(c, p, "", pluginFirstNonEmpty(epAuthor, "?"), 35, 5)
						rawText(c, pluginFirstNonEmpty(epAuthor, pluginEpisodeLabel(episode, i))).FontSize(18.5).FontWeight(700).TextColor(pal.strong).Grow(1).Shrink(1).MinWidth(0)
						a.pluginFeedFollowButton(c, p, fmt.Sprintf("%s:ans-fol:%d", prefix, i), ansCard)
					})
					if epVotes > 0 {
						rawText(c, fmt.Sprintf(tl("%s 人赞同了该回答"), feedFormatVoteCount(epVotes))).
							FontSize(17).TextColor(feedMutedColor()).SingleLine()
					}
					switch {
					case exp == nil || (!exp.open && exp.chapter == nil):
						ui.Row(c).AlignItems(ui.Center).Children(func() {
							loadBtn := ui.ButtonBase(c.Key(fmt.Sprintf("%s-load:%d", prefix, i))).FocusRing(false).Label(tl("展开此回答"))
							loadBtn.Children(func() {
								ui.Text(c, tl("展开此回答")).FontSize(17).FontWeight(500).TextColor(onOff(loadBtn.Hovered(), feedBlueTextColor(), feedLinkColor()))
							})
							if loadBtn.Clicked() {
								if fq.answers == nil {
									fq.answers = map[string]*pluginFeedExpanded{}
								}
								e := &pluginFeedExpanded{open: true}
								fq.answers[episode.ID] = e
								a.pluginFeedLoadChapter(p, e, fq.qid, episode.ID)
							}
						})
					case exp.loading && exp.chapter == nil:
						ui.Text(c, tl("正在加载正文…")).FontSize(17).TextColor(pal.muted)
					case exp.err != "" && exp.chapter == nil:
						a.pluginErrorBanner(c, fmt.Sprintf("%s:ans-err:%d", prefix, i), exp.err, func() {
							a.pluginFeedLoadChapter(p, exp, fq.qid, episode.ID)
						})
					case exp.chapter != nil:
						a.pluginFeedChapterContent(c, p, fmt.Sprintf("%s:ch:%d", prefix, i), exp.chapter, mainW-feedPx(40))
					}

					a.pluginFeedActionBar(c, p, fmt.Sprintf("%s:act:%d", prefix, i), ansCard, exp)
					if cb := p.feed.comments[ansCard.ID]; cb != nil && cb.open {
						a.pluginFeedInlineComments(c, p, fmt.Sprintf("%s:cm:%d", prefix, i), cb, 0)
					}
				})
			}
		})
	})
}

// ---------- Search / List / User Views for LayoutFeed ----------

func (a *app) pluginFeedSearchView(c *ui.Context, p *pluginApp, pg *pluginPage) {
	if pg == nil || pg.search == nil {
		return
	}
	l := pg.search
	prefix := "pl-" + p.id + "-feed-search"
	a.pluginFeedCanvas(c, p, prefix+"-scroll:"+pg.query+pg.list, &l.scroll, func(mainW float32) {
		if pg.user != nil {
			a.pluginFeedUserHeadCard(c, p, prefix+":u:"+pg.user.who.ID, pg.user)
		} else {
			ui.Row(c.Key(prefix+"-head")).FillWidth().Padding(18, 25).Gap(12).Radius(5).AlignItems(ui.Center).
				Background(pal.raised).Border(1, pal.cardBorder).Children(func() {
				rawText(c, onOff(pg.list != "", pg.title, pg.query)).FontSize(21).FontWeight(700).TextColor(pal.strong).SingleLine().Shrink(1).MinWidth(0)
				if l.loaded && pg.list == "" {
					ui.Text(c, tl(fmt.Sprintf("共找到 %d 条相关内容", len(l.items)))).FontSize(15.5).TextColor(pal.muted)
				}
			})
		}

		if len(l.items) == 0 {
			if pluginFeedNeedsAuth(p, l) {
				a.pluginFeedAuthPromptCard(c, p, prefix+":auth")
				return
			}
			a.pluginErrorBanner(c, prefix+":err", l.err, func() { a.pluginLoadSearchPage(p, pg, false) })
			switch {
			case l.loading || (!l.loaded && l.err == ""):
				a.pluginFeedEmptySheet(c, prefix+":loading", "正在搜索内容…")
			case l.loaded:
				a.pluginFeedEmptySheet(c, prefix+":empty", "没有找到相关内容")
			}
			return
		}

		ui.Column(c.Key(prefix+"-sheet")).FillWidth().Radius(5).Background(pal.raised).
			Border(1, pal.cardBorder).Children(func() {
			for i, card := range l.items {
				if i > 0 {
					ui.Box(c).Height(1).FillWidth().Background(pal.hairline)
				}
				a.pluginFeedCard(c, p, fmt.Sprintf("%s-card:%d:%s", prefix, i, card.ID), card, mainW)
			}
		})

		a.pluginErrorBanner(c, prefix+":more", l.err, func() { a.pluginLoadSearchPage(p, pg, true) })
		a.pluginLoadMoreBtn(c, prefix+":more", &l.auto, len(l.items), l.loading, l.hasMore, l.err, func() {
			a.pluginLoadSearchPage(p, pg, true)
		})
	})
}

func (a *app) pluginFeedUserHeadCard(c *ui.Context, p *pluginApp, key string, up *pluginUserPage) {
	prof := up.prof
	name, avatar := up.who.Name, ""
	if prof != nil {
		name, avatar = pluginFirstNonEmpty(prof.Name, name), prof.Avatar
	}
	ui.Row(c.Key(key)).FillWidth().Padding(22, 25).Gap(20).Radius(5).AlignItems(ui.Center).
		Background(pal.raised).Border(1, pal.cardBorder).Children(func() {
		a.pluginAvatar(c, p, avatar, name, 80)
		ui.Column(c).Gap(8).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			ui.Row(c).Gap(15).AlignItems(ui.Center).Children(func() {
				rawText(c, name).FontSize(23.5).FontWeight(700).TextColor(pal.strong).SingleLine().Shrink(1).MinWidth(0)
				if prof != nil && p.hasCap(plugin.CapInteract) && prof.ID != p.authInfo.UserID {
					target := plugin.UserList(up.who)
					st := p.noteState(target, &plugin.NoteSocial{Following: prof.Following})
					following := st.social.Following
					lbl := onOff(following, "已关注", "关注")
					b := ui.ButtonBase(c.Key(key + ":follow")).Height(38).PaddingX(20).Radius(5).Center().
						FocusRing(false).Label(tl(lbl))
					b.Background(onOff(following, pal.well, onOff(b.Hovered(), pal.accent.Alpha(0.88), pal.accent)))
					b.Children(func() {
						ui.Text(c, tl(lbl)).FontSize(16).FontWeight(600).TextColor(onOff(following, pal.muted, white))
					})
					if b.Clicked() {
						a.pluginInteract(p, st, target, plugin.InteractFollow)
					}
				}
			})
			if prof != nil {
				if prof.Desc != "" {
					rawText(c, prof.Desc).FontSize(17).LineHeight(1.45).TextColor(pal.text).MaxLines(2)
				}
				ui.Row(c).Gap(20).AlignItems(ui.Center).Children(func() {
					for _, stat := range []struct {
						n     int64
						label string
					}{{prof.Follows, "关注"}, {prof.Fans, "粉丝"}, {prof.Liked, "赞同"}} {
						ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
							rawText(c, fqFormatCompactCount(stat.n)).FontSize(17).FontWeight(600).TextColor(pal.strong)
							ui.Text(c, tl(stat.label)).FontSize(15.5).TextColor(pal.muted)
						})
					}
				})
			}
		})
	})
}

// ---------- Right Sidebar Rail (370px at 125% scale) ----------

func (a *app) pluginFeedRightRail(c *ui.Context, p *pluginApp, key string) {
	ui.Column(c.Key(key)).Width(pluginFeedSideW).Shrink(0).Gap(feedPx(10)).Children(func() {
		a.pluginFeedAccountCard(c, p, key+":acct")
		a.pluginFeedHotSearchCard(c, p, key+":hot")
	})
}

func (a *app) pluginFeedAccountCard(c *ui.Context, p *pluginApp, key string) {
	signedIn := p.authInfo.SignedIn
	ui.Column(c.Key(key)).FillWidth().Padding(20).Gap(18).Radius(5).
		Background(pal.raised).Border(1, pal.cardBorder).Children(func() {
		// Header row: icon + account name + Login/Account button
		ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Box(c).Size(35, 35).Radius(17.5).Center().Background(pal.accent.Alpha(0.12)).Children(func() {
				ui.Icon(c, iconUser).Size(19, 19).TextColor(pal.accent)
			})
			if signedIn && strings.TrimSpace(p.authInfo.Nickname) != "" {
				rawText(c, p.authInfo.Nickname).FontSize(18.5).FontWeight(600).TextColor(pal.strong).
					SingleLine().Grow(1).Shrink(1).MinWidth(0)
			} else {
				ui.Text(c, tl(onOff(signedIn, "已登录", "未登录知乎"))).FontSize(18.5).FontWeight(600).
					TextColor(pal.strong).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			}
			authLbl := onOff(signedIn, "账号", "登录")
			authBtn := ui.ButtonBase(c.Key(key + ":auth")).Height(33).PaddingX(15).Radius(5).Center().
				FocusRing(false).Label(tl(authLbl))
			authBtn.Background(onOff(authBtn.Hovered(), pal.accent.Alpha(0.88), pal.accent))
			authBtn.Children(func() {
				ui.Text(c, tl(authLbl)).FontSize(15).FontWeight(600).TextColor(white).SingleLine()
			})
			if authBtn.Clicked() {
				a.pluginOpenAuth(p)
			}
		})

		// 4 quick actions in a clean 4-column icon+label grid
		ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
			quickItem := func(id, label string, icon *ui.SVG, tint ui.Color, onClick func()) {
				b := ui.ButtonBase(c.Key(key+":q:"+id)).Column().Width(72).Padding(8, 0).Gap(8).
					AlignItems(ui.Center).Radius(7).FocusRing(false).Label(tl(label))
				if b.Hovered() {
					b.Background(pal.hover)
				}
				b.Children(func() {
					ui.Box(c).Size(42, 42).Radius(21).Center().Background(tint.Alpha(0.12)).Children(func() {
						ui.Icon(c, icon).Size(20, 20).TextColor(tint)
					})
					ui.Text(c, tl(label)).FontSize(14.5).TextColor(onOff(b.Hovered(), pal.strong, pal.muted)).SingleLine()
				})
				if b.Clicked() && onClick != nil {
					onClick()
				}
			}
			quickItem("hot", "热榜", iconFlame, feedRankTopColor(), func() { a.pluginFeedSelect(p, "hot") })
			quickItem("column", "专栏", iconBookOpen, pal.accent, func() { a.pluginFeedSelect(p, "column") })
			quickItem("fav", "收藏", iconStar, ui.Hex("#F59E0B"), func() {
				if !p.authInfo.SignedIn {
					a.pluginOpenAuth(p)
					return
				}
				a.pluginOpenListFor(p, tl("收藏"), "favlist")
			})
			quickItem("hist", "历史", iconHistory, ui.Hex("#10B981"), func() { a.openHubHistory() })
		})

		// Two side-by-side outlined Zhihu-blue buttons
		ui.Row(c).FillWidth().Gap(10).Children(func() {
			outlineBtn := func(id, label string, onClick func()) {
				b := ui.ButtonBase(c.Key(key+":"+id)).Grow(1).Height(44).Radius(5).Center().
					FocusRing(false).Label(tl(label)).Border(1, feedBlueTextColor().Alpha(0.55))
				if b.Hovered() {
					b.Background(pal.accent.Alpha(0.10))
				}
				b.Children(func() {
					ui.Text(c, tl(label)).FontSize(16).FontWeight(500).TextColor(feedBlueTextColor()).SingleLine()
				})
				if b.Clicked() && onClick != nil {
					onClick()
				}
			}
			outlineBtn("refresh-rec", "刷新推荐 ›", func() {
				for len(p.stack) > 0 {
					a.pluginPopFor(p)
				}
				p.root = pluginRootFeed
				p.feed.chanID = "recommend"
				p.feed.scrollOwner = ""
				a.pluginFeedLoad(p, "recommend", false)
			})
			outlineBtn("go-hot", "切换热榜 ›", func() {
				a.pluginFeedSelect(p, "hot")
			})
		})
	})
}

func (a *app) pluginFeedHotSearchCard(c *ui.Context, p *pluginApp, key string) {
	items := p.feed.hotSearch
	maxPages := max(1, (len(items)+pluginFeedHotPerPage-1)/pluginFeedHotPerPage)
	page := p.feed.hotSearchPage % maxPages
	start := page * pluginFeedHotPerPage
	end := min(len(items), start+pluginFeedHotPerPage)
	var slice []plugin.CatalogCard
	if start < len(items) {
		slice = items[start:end]
	}

	ui.Column(c.Key(key)).FillWidth().Padding(20).Gap(12.5).Radius(5).
		Background(pal.raised).Border(1, pal.cardBorder).Children(func() {
		// Header: flame + 大家都在搜 + ↻ 换一换
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Icon(c, iconFlame).Size(20, 20).TextColor(feedHotColor())
			ui.Text(c, tl("大家都在搜")).FontSize(18.5).FontWeight(700).TextColor(pal.strong).Grow(1).SingleLine()
			rotBtn := ui.ButtonBase(c.Key(key + ":rotate")).Height(30).PaddingX(5).Gap(5).Radius(5).
				AlignItems(ui.Center).FocusRing(false).Label(tl("换一换"))
			rotFg := onOff(rotBtn.Hovered(), pal.accent, pal.muted)
			rotBtn.Children(func() {
				ui.Icon(c, iconRefresh).Size(15.5, 15.5).TextColor(rotFg)
				ui.Text(c, tl("换一换")).FontSize(15).TextColor(rotFg).SingleLine()
			})
			if rotBtn.Clicked() {
				if len(items) > pluginFeedHotPerPage {
					p.feed.hotSearchPage = (page + 1) % maxPages
				} else {
					a.pluginFeedLoadHotSearch(p)
				}
			}
		})

		if len(slice) == 0 {
			if p.feed.hotSearchLoading {
				ui.Text(c, tl("载入中…")).FontSize(15.5).TextColor(pal.muted)
			} else {
				ui.Text(c, tl("这里暂时没有内容")).FontSize(15.5).TextColor(pal.muted)
			}
			return
		}

		ui.Column(c.Key(key + ":rows")).FillWidth().Gap(3).Children(func() {
			for i, item := range slice {
				it := item
				row := ui.ButtonBase(c.Key(fmt.Sprintf("%s:r:%d:%d", key, page, i))).FillWidth().Height(35).
					Gap(8).AlignItems(ui.Center).Justify(ui.Start).FocusRing(false).Label(rawStr(it.Title))
				hovered := row.Hovered()
				row.Children(func() {
					ui.Box(c).Size(5, 5).Radius(2.5).Background(pal.faint).Shrink(0)
					rawText(c, it.Title).FontSize(16.5).TextColor(onOff(hovered, pal.accent, pal.text)).
						SingleLine().Grow(1).Shrink(1).MinWidth(0)
					if heat := strings.TrimSpace(it.Remarks); heat != "" {
						rawText(c, heat).FontSize(14.5).TextColor(pal.faint).SingleLine().Shrink(0)
					}
					if badge := strings.TrimSpace(it.Score); badge != "" {
						isNew := badge == "新"
						bBg := onOff(isNew, pal.accent.Alpha(onOff(pal.dark, float32(0.22), 0.14)), feedHotColor().Alpha(onOff(pal.dark, float32(0.22), 0.14)))
						bFg := onOff(isNew, feedBlueTextColor(), onOff(pal.dark, ui.Hex("#FF7A45"), feedHotColor()))
						ui.Box(c).Size(22, 22).Radius(4).Center().Shrink(0).Background(bBg).Children(func() {
							rawText(c, badge).FontSize(13.5).FontWeight(600).TextColor(bFg).SingleLine()
						})
					}
				})
				if row.Clicked() {
					if strings.HasPrefix(it.ID, "question:") {
						a.pluginFeedOpenQuestion(p, pluginFirstNonEmpty(it.WorkID, it.ID), it)
					} else {
						a.pluginSearchFor(p, it.Title)
					}
				}
			}
		})
	})
}
