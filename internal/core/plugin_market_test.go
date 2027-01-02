package core

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"douyin/internal/hub"
	"douyin/internal/plugin"
)

func bundleZip(t *testing.T, id string) ([]byte, string) {
	t.Helper()
	b, ok := plugin.BuiltinBundle(id)
	if !ok {
		t.Fatalf("no embedded bundle %q", id)
	}
	var m plugin.Manifest
	if err := json.Unmarshal(b.ManifestJSON, &m); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string][]byte{"manifest.json": b.ManifestJSON}
	for name, data := range b.Files {
		files[name] = data
	}
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), m.Version
}

func TestPluginMarketListsInstallsUpdatesAndUninstalls(t *testing.T) {
	t.Cleanup(func() { hub.UnregisterSource("radio") })
	radioZip, radioVer := bundleZip(t, "radio")
	dongpianZip, dongpianVer := bundleZip(t, "dongpian")

	var mu sync.Mutex
	marketRadioVer := radioVer
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mux.HandleFunc("/index.json", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ver := marketRadioVer
		mu.Unlock()
		fmt.Fprintf(w, `{"plugins":[
			{"id":"radio","label":"网络电台","version":%q,"capabilities":["home","search"],"downloadUrl":%q},
			{"id":"dongpian","label":"懂片帝","version":%q,"official":true,"downloadUrl":%q}]}`,
			ver, srv.URL+"/radio.mdp", dongpianVer, srv.URL+"/dongpian.mdp")
	})
	mux.HandleFunc("/radio.mdp", func(w http.ResponseWriter, r *http.Request) { w.Write(radioZip) })
	mux.HandleFunc("/dongpian.mdp", func(w http.ResponseWriter, r *http.Request) { w.Write(dongpianZip) })
	marketSources = []string{srv.URL + "/index.json"}
	plugin.StandInOfficialMarket(t, srv.URL+"/index.json")
	t.Cleanup(func() { marketSources = nil })

	c := startCore(t, Config{})
	market := func() map[string]MarketPlugin {
		t.Helper()
		var resp struct {
			Plugins []MarketPlugin `json:"plugins"`
		}
		if st := call(t, c, "GET", "/api/v1/plugins/market", nil, &resp); st != http.StatusOK {
			t.Fatalf("GET /api/v1/plugins/market status = %d", st)
		}
		out := map[string]MarketPlugin{}
		for _, p := range resp.Plugins {
			out[p.ID] = p
		}
		return out
	}
	hasMode := func(id string) bool {
		t.Helper()
		var ms struct {
			Modes []ModeInfo `json:"modes"`
		}
		if st := call(t, c, "GET", "/api/v1/modes", nil, &ms); st != http.StatusOK {
			t.Fatalf("GET /api/v1/modes status = %d", st)
		}
		return slices.ContainsFunc(ms.Modes, func(m ModeInfo) bool { return string(m.ID) == id && m.IsPlugin })
	}

	got := market()
	if got["dongpian"].State != MarketInstalled || got["radio"].State != MarketNotInstalled || got["radio"].Label != "网络电台" {
		t.Fatalf("fresh market = %+v", got)
	}
	if hasMode("radio") {
		t.Fatal("radio is a mode before it is installed")
	}

	if st := call(t, c, "POST", "/api/v1/plugins/market/radio/install", nil, nil); st != http.StatusOK {
		t.Fatalf("install radio status = %d", st)
	}
	if !hasMode("radio") || market()["radio"].State != MarketInstalled {
		t.Fatalf("radio not installed: market=%+v", market()["radio"])
	}

	mu.Lock()
	marketRadioVer = "99.0.0"
	mu.Unlock()
	if r := market()["radio"]; r.State != MarketUpdateAvailable || r.InstalledVersion != radioVer || r.Version != "99.0.0" {
		t.Fatalf("radio after a newer market version = %+v", r)
	}

	if st := call(t, c, "DELETE", "/api/v1/plugins/dongpian", nil, nil); st != http.StatusOK {
		t.Fatalf("uninstall preinstalled dongpian status = %d", st)
	}
	if hasMode("dongpian") || market()["dongpian"].State != MarketNotInstalled {
		t.Fatalf("dongpian still installed: %+v", market()["dongpian"])
	}
	if st := call(t, c, "POST", "/api/v1/plugins/market/dongpian/install", nil, nil); st != http.StatusOK {
		t.Fatalf("reinstall dongpian status = %d", st)
	}
	if !hasMode("dongpian") || market()["dongpian"].State != MarketInstalled {
		t.Fatalf("dongpian not back: %+v", market()["dongpian"])
	}

	if st := call(t, c, "POST", "/api/v1/plugins/market/nope/install", nil, nil); st != http.StatusNotFound {
		t.Fatalf("install unknown plugin status = %d, want 404", st)
	}
}

// The apps show the last market at once, with what is installed now, and keep
// it when its source cannot be reached (#2065).
func TestPluginMarketAnswersFromTheLastFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"plugins":[{"id":"extra-demo","label":"Extra","version":"1.0.0","downloadUrl":"https://example.com/x.mdp"}]}`)
	}))
	marketSources = []string{srv.URL + "/index.json"}
	t.Cleanup(func() { marketSources = nil })

	c := startCore(t, Config{})
	source := ""
	states := func(path string) map[string]string {
		t.Helper()
		var resp struct {
			Plugins []MarketPlugin `json:"plugins"`
		}
		if st := call(t, c, "GET", path, nil, &resp); st != http.StatusOK {
			t.Fatalf("GET %s status = %d", path, st)
		}
		out := map[string]string{}
		for _, p := range resp.Plugins {
			out[p.ID] = p.State
			if p.ID == "extra-demo" {
				source = p.Source
			}
		}
		return out
	}
	const local, remote = "/api/v1/plugins/market?remote=false", "/api/v1/plugins/market"
	if got := states(local); got["dongpian"] != MarketInstalled || got["extra-demo"] != "" {
		t.Fatalf("before the first fetch: %v", got)
	}
	states(remote)
	srv.Close()
	if st := call(t, c, "DELETE", "/api/v1/plugins/dongpian", nil, nil); st != http.StatusOK {
		t.Fatalf("uninstall status = %d", st)
	}
	for _, path := range []string{local, remote} {
		if got := states(path); got["dongpian"] != MarketNotInstalled || got["extra-demo"] != MarketNotInstalled {
			t.Errorf("%s with the source gone: %v", path, got)
		}
		if source != marketSources[0] {
			t.Errorf("%s: extra-demo is from %q", path, source)
		}
	}
	marketSources = nil
	if got := states(local); got["extra-demo"] != "" {
		t.Errorf("a source taken off still lists its plugin: %v", got)
	}
}

// A plugin this app is too old for is listed with the reason, not offered as
// an update, and refused before its package is downloaded (#1902).
func TestPluginMarketRefusesWhatTheAppIsTooOldFor(t *testing.T) {
	downloads := 0
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mux.HandleFunc("/index.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"plugins":[
			{"id":"newer","label":"新插件","version":"1.0.0","requires":["kit.v99"],"minAppVersion":"99.0.0","downloadUrl":%[1]q},
			{"id":"dongpian","label":"懂片帝","version":"99.0.0","requires":["kit.v99"],"minAppVersion":"99.0.0","downloadUrl":%[1]q}]}`, srv.URL+"/p.mdp")
	})
	mux.HandleFunc("/p.mdp", func(w http.ResponseWriter, r *http.Request) { downloads++ })
	marketSources = []string{srv.URL + "/index.json"}
	plugin.StandInOfficialMarket(t, srv.URL+"/index.json")
	t.Cleanup(func() { marketSources = nil })

	c := startCore(t, Config{})
	var resp struct {
		Plugins []MarketPlugin `json:"plugins"`
	}
	call(t, c, "GET", "/api/v1/plugins/market", nil, &resp)
	const why = "请先升级到 v99.0.0 或更高版本"
	for id, state := range map[string]string{"newer": MarketNotInstalled, "dongpian": MarketInstalled} {
		i := slices.IndexFunc(resp.Plugins, func(p MarketPlugin) bool { return p.ID == id })
		if i < 0 || resp.Plugins[i].State != state || !strings.Contains(resp.Plugins[i].Unsupported, why) {
			t.Errorf("%s in the market: %+v", id, resp.Plugins)
		}
	}
	var refused struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if st := call(t, c, "POST", "/api/v1/plugins/market/newer/install", nil, &refused); st != http.StatusBadRequest || !strings.Contains(refused.Error.Message, why) || downloads != 0 {
		t.Errorf("install: %d %+v after %d downloads", st, refused, downloads)
	}
}
