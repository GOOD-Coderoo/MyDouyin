package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"douyin/internal/netproxy"
	"douyin/internal/plugin"
)

// marketSources are Plugin Market indexes merged after the official one and
// the settings' PluginMarketURLs. Tests point it at a local index.
var marketSources []string

// Market states of GET /api/v1/plugins/market.
const (
	MarketNotInstalled    = "not_installed"
	MarketInstalled       = "installed"
	MarketUpdateAvailable = "update_available"
)

// MarketPlugin is one card of GET /api/v1/plugins/market: the market's
// version and what this core has installed of it.
type MarketPlugin struct {
	ID               string   `json:"id"`
	Label            string   `json:"label"`
	Description      string   `json:"description"`
	Author           string   `json:"author,omitempty"`
	Version          string   `json:"version"`
	InstalledVersion string   `json:"installedVersion,omitempty"`
	State            string   `json:"state"`
	Group            string   `json:"group,omitempty"`
	AccentColor      string   `json:"accentColor,omitempty"`
	Capabilities     []string `json:"capabilities"`
	Tags             []string `json:"tags"`
	Official         bool     `json:"official,omitempty"`
	IconURL          string   `json:"iconUrl,omitempty"`
	// Source is the subscription (Settings.PluginMarketURLs) that carries it.
	Source           string `json:"source,omitempty"`
	ReplacesOfficial bool   `json:"replacesOfficial,omitempty"`
	// Requires is what the market's version needs of the app, Unsupported why
	// this one cannot run it, "" when it can. Installing it answers the same.
	Requires    []string `json:"requires,omitempty"`
	Unsupported string   `json:"unsupported,omitempty"`
}

func (c *Core) marketClient() *http.Client {
	return plugin.NewMarketHTTPClient(c.env.settings.Get().ProxyURL)
}

func (c *Core) fetchMarket(ctx context.Context) ([]plugin.MarketItem, error) {
	// The sources are asked one after another: slow ones must not outlast the
	// 45 s the apps wait, or the official plugins would not show either.
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	items, err := plugin.FetchMarket(ctx, c.marketClient(), c.marketURLs())
	c.marketMu.Lock()
	defer c.marketMu.Unlock()
	if err != nil {
		// A source that could not be read keeps what it last listed.
		for _, it := range c.savedMarket() {
			if _, ok := findMarketItem(items, it.ID); !ok {
				items = append(items, it)
			}
		}
	}
	c.market = items
	saved := make([]savedMarketItem, len(items))
	for i, it := range items {
		saved[i] = savedMarketItem{it, it.Source, it.ReplacesOfficial}
	}
	if raw, merr := json.Marshal(saved); merr == nil {
		_ = writeFileAtomic(c.marketFile(), raw)
	}
	return items, err
}

func (c *Core) marketURLs() []string {
	return append(c.env.settings.Get().PluginMarketURLs, marketSources...)
}

// savedMarketItem keeps what an index may not say of itself and MarketItem
// leaves out of its JSON.
type savedMarketItem struct {
	plugin.MarketItem
	Source           string `json:"source,omitempty"`
	ReplacesOfficial bool   `json:"replacesOfficial,omitempty"`
}

func (c *Core) marketFile() string { return filepath.Join(c.env.cacheDir, "plugin-market.json") }

// savedMarket is the market as last fetched, by an earlier run too; before the
// first fetch, the official plugins this build knows. What came from a source
// taken off since is left out.
func (c *Core) savedMarket() []plugin.MarketItem {
	var saved []savedMarketItem
	if raw, err := os.ReadFile(c.marketFile()); err != nil || json.Unmarshal(raw, &saved) != nil {
		return plugin.SeedMarketItems()
	}
	urls := c.marketURLs()
	items := make([]plugin.MarketItem, 0, len(saved))
	for _, s := range saved {
		if s.Source != "" && !slices.Contains(urls, s.Source) {
			continue
		}
		it := s.MarketItem
		it.Source, it.ReplacesOfficial = s.Source, s.ReplacesOfficial
		items = append(items, it)
	}
	return items
}

func (c *Core) marketItem(ctx context.Context, id string) (plugin.MarketItem, bool) {
	c.marketMu.Lock()
	cached := c.market
	c.marketMu.Unlock()
	if it, ok := findMarketItem(cached, id); ok {
		return it, true
	}
	items, _ := c.fetchMarket(ctx)
	return findMarketItem(items, id)
}

func findMarketItem(items []plugin.MarketItem, id string) (plugin.MarketItem, bool) {
	i := slices.IndexFunc(items, func(it plugin.MarketItem) bool { return it.ID == id })
	if i < 0 {
		return plugin.MarketItem{}, false
	}
	return items[i], true
}

// listPluginMarket serves GET /api/v1/plugins/market. Its warning is why a
// source could not be read; the others' plugins are listed all the same.
// ?remote=false answers at once from the last fetch, for the apps to show
// while they ask again (#2065).
func (c *Core) listPluginMarket(r *http.Request) (any, error) {
	if r.URL.Query().Get("remote") == "false" {
		return map[string]any{"plugins": marketPlugins(c.savedMarket(), c.plugins.Manifests())}, nil
	}
	if q := r.URL.Query(); q.Get("refresh") == "1" || q.Get("force") == "1" {
		netproxy.InvalidateReleaseIndex()
	}
	items, err := c.fetchMarket(r.Context())
	out := map[string]any{"plugins": marketPlugins(items, c.plugins.Manifests())}
	if err != nil {
		out["warning"] = err.Error()
	}
	return out, nil
}

// marketPlugins lists the market's plugins, then installed plugins the market does not carry.
func marketPlugins(items []plugin.MarketItem, installed []plugin.Manifest) []MarketPlugin {
	byID := make(map[string]plugin.Manifest, len(installed))
	for _, m := range installed {
		byID[m.ID] = m
	}
	out := make([]MarketPlugin, 0, len(items)+len(installed))
	listed := make(map[string]bool, len(items))
	for _, it := range items {
		listed[it.ID] = true
		m, ok := byID[it.ID]
		out = append(out, toMarketPlugin(it, m, ok))
	}
	for _, m := range installed {
		if listed[m.ID] {
			continue
		}
		out = append(out, toMarketPlugin(plugin.MarketItem{
			ID:           m.ID,
			Name:         m.Name,
			Label:        m.Label,
			Version:      m.Version,
			Group:        m.EffectiveGroup(),
			AccentColor:  m.EffectiveAccent(),
			Capabilities: m.Capabilities,
		}, m, true))
	}
	return out
}

func toMarketPlugin(it plugin.MarketItem, inst plugin.Manifest, installed bool) MarketPlugin {
	p := MarketPlugin{
		ID:               it.ID,
		Label:            adaptFirst(strings.TrimSpace(it.Label), strings.TrimSpace(it.Name), it.ID),
		Description:      it.Description,
		Author:           it.Author,
		Version:          it.Version,
		State:            MarketNotInstalled,
		Group:            it.Group,
		AccentColor:      it.AccentColor,
		Capabilities:     append([]string{}, it.Capabilities...),
		Tags:             append([]string{}, it.Tags...),
		Official:         it.Official,
		IconURL:          it.IconURL,
		Source:           it.Source,
		ReplacesOfficial: it.ReplacesOfficial,
		Requires:         it.Requires,
	}
	if err := it.CheckHost(); err != nil {
		p.Unsupported = err.Error()
	}
	if !installed {
		return p
	}
	p.InstalledVersion = inst.Version
	p.State = MarketInstalled
	// An update this app cannot run is not offered: the installed one goes on.
	if p.Unsupported == "" && it.Version != "" && inst.Version != "" && plugin.CompareVersions(it.Version, inst.Version) > 0 {
		p.State = MarketUpdateAvailable
	}
	if len(inst.PNGBytes) > 0 || len(inst.IconBytes) > 0 {
		p.IconURL = "/api/v1/modes/" + inst.ID + "/icon"
	}
	return p
}

// installMarketPlugin serves POST /api/v1/plugins/market/{id}/install: it
// downloads the market's bundle and installs it, an update included.
func (c *Core) installMarketPlugin(r *http.Request) (any, error) {
	id := strings.TrimSpace(r.PathValue("id"))
	item, ok := c.marketItem(r.Context(), id)
	if !ok {
		return nil, errNotFound("插件市场里没有：" + id)
	}
	if err := item.CheckHost(); err != nil {
		return nil, errBadRequest(err.Error())
	}
	bundle, err := plugin.PullMarketItem(r.Context(), c.marketClient(), item)
	if err != nil {
		return nil, ErrUpstream(fmt.Errorf("下载插件 %s 失败：%w", id, err))
	}
	var manifest struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(bundle.ManifestJSON, &manifest) != nil || strings.TrimSpace(manifest.ID) != id {
		return nil, errBadRequest(fmt.Sprintf("市场里的 %s 下载到的插件包是 %q", id, manifest.ID))
	}
	info, err := c.installBundle(bundle)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "plugin": info}, nil
}
