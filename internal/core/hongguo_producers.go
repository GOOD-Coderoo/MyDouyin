package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"douyin/internal/atomicfile"
	"douyin/internal/hg"
)

// hgProducerPrefix leads the author id of a 出品方, whose page is the feed
// author:producer:<id>.
const hgProducerPrefix = "producer:"

// hgProducer is a 出品方: the account 红果 gives a drama's (#1707), or where
// it gives none, the company its search cards name (#1651), UserID "".
type hgProducer struct {
	UserID string `json:"userId,omitempty"`
	Name   string `json:"name"`
}

var hgProducerAccount = regexp.MustCompile(`^(\d+):(.+)$`)

// id is producer:<account>:<name>, or producer:<name> without an account.
func (p hgProducer) id() string {
	if p.UserID == "" {
		return hgProducerPrefix + p.Name
	}
	return hgProducerPrefix + p.UserID + ":" + p.Name
}

// parseHGProducer reads what follows hgProducerPrefix in an id.
func parseHGProducer(id string) hgProducer {
	if m := hgProducerAccount.FindStringSubmatch(id); m != nil {
		return hgProducer{UserID: m[1], Name: m[2]}
	}
	return hgProducer{Name: id}
}

// same is whether p and q are one 出品方: one followed before its account was
// known has only the name.
func (p hgProducer) same(q hgProducer) bool {
	return p.Name == q.Name || p.UserID != "" && p.UserID == q.UserID
}

// hgFollowedProducer is a 出品方 followed on this device. 红果's own follow
// asks for an account the 出品方 may not have, so none is sent there.
type hgFollowedProducer struct {
	hgProducer
	Avatar     string    `json:"avatar,omitempty"`
	FollowedAt time.Time `json:"followedAt"`
	// Seen are the newest dramas its page showed the user, or had when 检查更新
	// first read it, and New how many came out before them since (#1707).
	Seen []string `json:"seen,omitempty"`
	New  int      `json:"new,omitempty"`
}

func hgProducersFile(profileDir string) string {
	return filepath.Join(profileDir, "hongguo-producers.json")
}

func loadHGProducers(profileDir string) []hgFollowedProducer {
	var list []hgFollowedProducer
	if data, err := os.ReadFile(hgProducersFile(profileDir)); err == nil {
		_ = json.Unmarshal(data, &list)
	}
	return list
}

func (h *hongguoMode) followsProducer(p hgProducer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return p.Name != "" && slices.ContainsFunc(h.producers, func(f hgFollowedProducer) bool { return f.same(p) })
}

func (h *hongguoMode) followProducer(p hgProducer, on bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(h.producers), func(f hgFollowedProducer) bool { return f.same(p) })
	if on {
		next = slices.Insert(next, 0, hgFollowedProducer{hgProducer: p, Avatar: h.producerAvatars[p.id()], FollowedAt: time.Now()})
	}
	return h.saveProducersLocked(next)
}

// saveProducersLocked is called with h.mu held.
func (h *hongguoMode) saveProducersLocked(next []hgFollowedProducer) error {
	if h.e.profileDir != "" {
		data, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if err := atomicfile.Write(hgProducersFile(h.e.profileDir), data, 0o600); err != nil {
			return err
		}
	}
	h.producers = next
	return nil
}

// sawProducer records that the user opened the page of p, now with works.
func (h *hongguoMode) sawProducer(p hgProducer, works []hg.Series) {
	h.mu.Lock()
	defer h.mu.Unlock()
	next := slices.Clone(h.producers)
	i := slices.IndexFunc(next, func(f hgFollowedProducer) bool { return f.same(p) })
	if i < 0 {
		return
	}
	next[i].hgProducer, next[i].Avatar = p, h.producerAvatars[p.id()]
	next[i].Seen, next[i].New = seriesIDs(works), 0
	_ = h.saveProducersLocked(next)
}

func seriesIDs(works []hg.Series) []string {
	ids := make([]string, len(works))
	for i, s := range works {
		ids[i] = s.ID
	}
	return ids
}

// checkProducers reads the newest dramas of each 出品方 followed that has an
// account, and is how many have some the user has not seen.
func (h *hongguoMode) checkProducers(ctx context.Context) int {
	ctx, cancel := context.WithTimeout(ctx, hgUpdateBudget)
	defer cancel()
	h.mu.Lock()
	followed := slices.Clone(h.producers)
	h.mu.Unlock()
	works := make([][]string, len(followed))
	var wg sync.WaitGroup
	for worker := range hgUpdateLoads {
		wg.Go(func() {
			for i := worker; i < len(followed); i += hgUpdateLoads {
				if id := followed[i].UserID; id != "" {
					page, _ := h.svc.PersonWorks(ctx, id, "")
					works[i] = seriesIDs(page.Items)
				}
			}
		})
	}
	wg.Wait()

	h.mu.Lock()
	defer h.mu.Unlock()
	next := slices.Clone(h.producers) // followed or opened meanwhile
	for i, ids := range works {
		at := slices.IndexFunc(next, func(f hgFollowedProducer) bool { return f.same(followed[i].hgProducer) })
		if at < 0 || len(ids) == 0 {
			continue
		}
		p := &next[at]
		if len(p.Seen) == 0 {
			p.Seen = ids
		}
		p.New = slices.IndexFunc(ids, func(id string) bool { return slices.Contains(p.Seen, id) })
		if p.New < 0 { // a whole page of them
			p.New = len(ids)
		}
	}
	_ = h.saveProducersLocked(next)
	return countNewProducers(next)
}

func countNewProducers(ps []hgFollowedProducer) (n int) {
	for _, p := range ps {
		if p.New > 0 {
			n++
		}
	}
	return n
}

// producersLabel is 追剧's 出品方 tab, saying how many have new dramas.
func (h *hongguoMode) producersLabel() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := countNewProducers(h.producers); n > 0 {
		return fmt.Sprintf("出品方 · %d家上新", n)
	}
	return "出品方"
}

// producerCard heads a 出品方's page and stands for it among those followed.
func (h *hongguoMode) producerCard(p hgProducer, avatar, subtitle, signature string, followers any) MediaCard {
	return *authorHero(h.e, ModeHongguo, p.id(), p.Name, avatar, subtitle, map[string]any{
		"kind": "user", "followed": h.followsProducer(p), "canFollow": true, "signature": signature, "followers": followers,
	})
}

// producerFeed is a 出品方's page: its works, and at the top who it is.
func (h *hongguoMode) producerFeed(ctx context.Context, p hgProducer, cursor string) (FeedPage, error) {
	who, page, err := h.svc.ProducerWorks(ctx, p.UserID, p.Name, cursor)
	if err != nil {
		return FeedPage{}, hgError(err)
	}
	out := FeedPage{Items: h.cards(page.Items), HasMore: page.HasMore, NextCursor: hgNext(page.HasMore, page.Cursor)}
	if cursor != "" {
		return out, nil
	}
	signature := "红果没有这家出品方的主页，这里是搜得到的作品"
	if who.UserID == "" {
		h.addKnownWorks(&out, p)
	} else {
		p = hgProducer{UserID: who.UserID, Name: who.Name}
		signature = who.Intro
		if who.HongguoID != "" {
			signature = joinNonEmpty("\n", "红果号："+who.HongguoID, who.Intro)
		}
	}
	h.mu.Lock()
	h.producerAvatars[p.id()] = who.AvatarURL
	h.mu.Unlock()
	h.sawProducer(p, page.Items)
	var followers any
	if who.Followers > 0 {
		followers = who.Followers
	}
	hero := h.producerCard(p, who.AvatarURL, "出品方", signature, followers)
	out.Hero = &hero
	return out, nil
}

// addKnownWorks puts the dramas opened from this 出品方 on its page, which a
// search by its name may miss.
func (h *hongguoMode) addKnownWorks(out *FeedPage, p hgProducer) {
	h.mu.Lock()
	var ids []string
	for id, producer := range h.producerOf {
		if producer.same(p) {
			ids = append(ids, id)
		}
	}
	h.mu.Unlock()
	slices.Sort(ids)
	for _, id := range ids {
		if s, ok := h.series.get(id); ok && !slices.ContainsFunc(out.Items, func(c MediaCard) bool { return c.ID == id }) {
			out.Items = append(out.Items, h.card(s))
		}
	}
}

// knownProducer is the 出品方 of a drama whose page was opened.
func (h *hongguoMode) knownProducer(seriesID string) hgProducer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.producerOf[seriesID]
}

func (h *hongguoMode) noteProducer(seriesID string, p hgProducer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.producerOf[seriesID] = p
}

// trackProducers is 追剧 → 出品方, those followed.
func (h *hongguoMode) trackProducers() []MediaCard {
	h.mu.Lock()
	followed := slices.Clone(h.producers)
	h.mu.Unlock()
	out := make([]MediaCard, 0, len(followed))
	for _, p := range followed {
		c := h.producerCard(p.hgProducer, p.Avatar, "已关注的出品方", "", nil)
		if p.New > 0 {
			c.Extra["update"] = fmt.Sprintf("上新%d部", p.New)
		}
		out = append(out, c)
	}
	return out
}

// interactFollow follows the 出品方 in.AuthorID names, or the one of the
// drama in.ID, whose page has it.
func (h *hongguoMode) interactFollow(in Interaction) (PlayActions, error) {
	producer := h.knownProducer(in.ID)
	if id, ok := strings.CutPrefix(in.AuthorID, hgProducerPrefix); ok {
		producer = parseHGProducer(id)
	}
	if producer.Name == "" {
		return PlayActions{}, ErrUnsupported("没有找到这部剧的出品方")
	}
	if err := h.followProducer(producer, in.On); err != nil {
		return PlayActions{}, err
	}
	return PlayActions{CanCollect: true, Collected: h.isFavorited(in.ID), CanFollow: true, Followed: in.On}, nil
}
