package netproxy

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const forkManifestURL = "https://github.com/GOOD-Coderoo/MyDouyin/releases/latest/download/update-windows-amd64.json"

// A fork build's update checks and downloads are addressed directly on its own
// GitHub Releases; the first source that answers wins, and the others stand
// in when GitHub is slow or blocked.
func TestForkReleaseMirrorUsesGitHubAndChinaMirrors(t *testing.T) {
	t.Run("direct GitHub answers", func(t *testing.T) {
		w := &web{pages: map[string]func(*http.Request) *http.Response{
			"https://github.com/GOOD-Coderoo/MyDouyin/": text(`{"version":"0.3.33"}`),
		}}
		got, err := fetch(t, WithForkReleaseMirror(w), forkManifestURL)
		if got != `{"version":"0.3.33"}` || err != nil {
			t.Fatalf("manifest = %q, %v; want direct GitHub", got, err)
		}
		w.mu.Lock()
		hosts := append([]string(nil), w.hosts...)
		w.mu.Unlock()
		if len(hosts) != 1 || hosts[0] != "github.com" {
			t.Fatalf("hosts = %v, want only [github.com]", hosts)
		}
	})

	t.Run("GitHub fails then mirrors answer", func(t *testing.T) {
		w := &web{pages: map[string]func(*http.Request) *http.Response{
			"https://wget.la/": func(*http.Request) *http.Response {
				return &http.Response{StatusCode: 404, Body: http.NoBody, Request: nil}
			},
			"https://gh-proxy.org/": text(`{"version":"0.3.33"}`),
		}}
		got, err := fetch(t, WithForkReleaseMirror(w), forkManifestURL)
		if got != `{"version":"0.3.33"}` || err != nil {
			t.Fatalf("manifest = %q, %v; want the mirror's copy", got, err)
		}
		w.mu.Lock()
		hosts := append([]string(nil), w.hosts...)
		w.mu.Unlock()
		want := []string{"github.com", "wget.la", "gh-proxy.org"}
		if len(hosts) != len(want) {
			t.Fatalf("hosts = %v, want %v", hosts, want)
		}
		for i := range want {
			if hosts[i] != want[i] {
				t.Fatalf("hosts = %v, want %v", hosts, want)
			}
		}
	})

	t.Run("chosen source stays first", func(t *testing.T) {
		defer SetReleaseSource("")
		SetReleaseSource("gh-proxy.com")
		w := &web{pages: map[string]func(*http.Request) *http.Response{
			"https://gh-proxy.com/": text(`{"version":"0.3.33"}`),
		}}
		got, err := fetch(t, WithForkReleaseMirror(w), forkManifestURL)
		if got != `{"version":"0.3.33"}` || err != nil {
			t.Fatalf("manifest = %q, %v; want the chosen source", got, err)
		}
		w.mu.Lock()
		hosts := append([]string(nil), w.hosts...)
		w.mu.Unlock()
		if len(hosts) != 1 || hosts[0] != "gh-proxy.com" {
			t.Fatalf("hosts = %v, want only [gh-proxy.com]", hosts)
		}
	})
}

// A fork archive that breaks off on GitHub continues from the next mirror at
// the byte it reached, rather than starting over or failing the update.
func TestForkReleaseMirrorResumesArchiveFromAnotherMirror(t *testing.T) {
	defer func(d time.Duration) { assetStallTimeout = d }(assetStallTimeout)
	assetStallTimeout = 50 * time.Millisecond
	const file = "0123456789abcdef"
	// Manifests published before updates.url used the version tag for archives
	// (v0.3.32 in the fork's current Release); newer ones use latest/download.
	const archive = "https://github.com/GOOD-Coderoo/MyDouyin/releases/download/v0.3.32/mydouyin-0.3.32-windows-amd64.tar.gz"
	w := &web{pages: map[string]func(*http.Request) *http.Response{
		"https://github.com/GOOD-Coderoo/MyDouyin/": func(req *http.Request) *http.Response {
			return &http.Response{
				StatusCode:    200,
				Body:          brokenBody{r: strings.NewReader(file[:6])},
				ContentLength: int64(len(file)),
				Request:       req,
			}
		},
		"https://wget.la/": func(req *http.Request) *http.Response {
			return text(file)(req)
		},
	}}
	got, err := fetch(t, WithForkReleaseMirror(w), archive)
	if got != file || err != nil {
		t.Fatalf("download = %q, %v; want %q resumed on the mirror", got, err, file)
	}
	w.mu.Lock()
	hosts := append([]string(nil), w.hosts...)
	w.mu.Unlock()
	if len(hosts) < 2 || hosts[0] != "github.com" || hosts[len(hosts)-1] != "wget.la" {
		t.Fatalf("hosts = %v, want GitHub then wget.la", hosts)
	}
}

func TestForkReleaseMirrorURLAndPage(t *testing.T) {
	defer SetReleaseSource("")
	SetReleaseSource("")
	for name, want := range map[string]string{
		"update-windows-amd64.json":        "https://wget.la/https://github.com/GOOD-Coderoo/MyDouyin/releases/latest/download/update-windows-amd64.json",
		"mydouyin-setup-0.3.33-amd64.exe":  "https://wget.la/https://github.com/GOOD-Coderoo/MyDouyin/releases/latest/download/mydouyin-setup-0.3.33-amd64.exe",
		"mydouyin-tv-0.4.12-universal.apk": "https://wget.la/https://github.com/GOOD-Coderoo/MyDouyin/releases/download/mobile-latest/mydouyin-tv-0.4.12-universal.apk",
	} {
		if got := MirrorURL(name); got != want {
			t.Errorf("MirrorURL(%q) = %q, want %q", name, got, want)
		}
	}
	if ReleasePage != "https://github.com/GOOD-Coderoo/MyDouyin/releases/latest" {
		t.Errorf("ReleasePage = %q", ReleasePage)
	}
}
