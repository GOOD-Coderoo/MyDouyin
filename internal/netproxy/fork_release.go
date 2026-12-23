package netproxy

import (
	"net/url"
	"strings"
)

// forkGitHubRepo and forkGitHubRelease are where this fork publishes its own
// updates. Its binaries are signed with the fork's key, so they must come
// from the fork's GitHub Releases and never from the upstream repository.
const (
	forkGitHubRepo    = "GOOD-Coderoo/MyDouyin"
	forkGitHubRelease = "/" + forkGitHubRepo + "/releases/"
)

// forkReleaseFileOf recognizes a file of the fork's GitHub Releases:
//
//	https://github.com/GOOD-Coderoo/MyDouyin/releases/latest/download/<name>
//	https://github.com/GOOD-Coderoo/MyDouyin/releases/download/<tag>/<name>
//
// The direct GitHub path is kept in releaseFile.github; releaseCandidates
// adds the mainland China mirrors in front of GitHub for the same file.
func forkReleaseFileOf(u *url.URL) (releaseFile, bool) {
	if u == nil || u.Scheme != "https" || u.Host != "github.com" {
		return releaseFile{}, false
	}
	rest, ok := strings.CutPrefix(u.Path, forkGitHubRelease)
	if !ok {
		return releaseFile{}, false
	}
	var name string
	switch {
	case strings.HasPrefix(rest, "latest/download/"):
		name = strings.TrimPrefix(rest, "latest/download/")
	case strings.HasPrefix(rest, "download/"):
		tag, file, ok := strings.Cut(strings.TrimPrefix(rest, "download/"), "/")
		if !ok || tag == "" || file == "" {
			return releaseFile{}, false
		}
		name = file
	default:
		return releaseFile{}, false
	}
	if name == "" || strings.Contains(name, "/") {
		return releaseFile{}, false
	}
	gh := *u
	gh.RawQuery, gh.Fragment = "", ""
	return releaseFile{name: name, github: &gh, small: isForkReleaseManifest(name)}, true
}

// isForkReleaseManifest reports whether name is a small manifest or checksum
// that can be read whole and retried on another mirror. Archives, installers
// and APKs stream with resumingBody instead.
func isForkReleaseManifest(name string) bool {
	if name == "SHA256SUMS" || name == "mobile-latest.json" || name == "companion-latest.json" {
		return true
	}
	return strings.HasPrefix(name, "update-") && strings.HasSuffix(name, ".json")
}

// forkReleaseGitHubURL is the GitHub address of a file of the fork's latest
// desktop release, or mobile-latest for the Android TV rolling release. It
// returns nil for a name that is not a bare file name.
func forkReleaseGitHubURL(name string) *url.URL {
	if name == "" || strings.Contains(name, "/") {
		return nil
	}
	path := forkGitHubRelease + "latest/download/" + url.PathEscape(name)
	if name == "mobile-latest.json" ||
		strings.HasPrefix(name, "mydouyin-tv-") ||
		strings.HasPrefix(name, "mydouyin-ios-") {
		path = forkGitHubRelease + "download/mobile-latest/" + url.PathEscape(name)
	}
	return &url.URL{Scheme: "https", Host: "github.com", Path: path}
}
