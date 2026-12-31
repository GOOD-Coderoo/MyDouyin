package live

import "testing"

func TestParsePandaTVInputs(t *testing.T) {
	for _, raw := range []string{
		"pandatv:HeavenInc",
		"pandalive:heaveninc",
		"https://www.pandalive.co.kr/play/heaveninc",
		"https://www.pandalive.co.kr/live/play/heaveninc",
		"https://m.pandalive.co.kr/play/heaveninc?ref=share",
		"pandalive.co.kr/channel/heaveninc/notice",
	} {
		got := ParseInput(raw, "")
		if !got.OK || got.Platform != PlatformPandaTV || got.RoomID != "heaveninc" || got.URL != "https://www.pandalive.co.kr/play/heaveninc" {
			t.Errorf("ParseInput(%q) = %+v", raw, got)
		}
		if !IsDirectLinkOrCommand(raw) {
			t.Errorf("%q was not recognized as direct input", raw)
		}
	}
	for _, raw := range []string{"https://www.pandalive.co.kr/", "https://www.pandalive.co.kr/live"} {
		if got := ParseInput(raw, ""); got.Platform != PlatformWeb {
			t.Errorf("site page %q = %+v", raw, got)
		}
	}
	if !IsLivePlatform(PlatformPandaTV) || !Overseas(PlatformPandaTV) || !OverseasImageHost("cdn.pandalive.co.kr") {
		t.Fatal("PandaTV platform flags are incomplete")
	}
}
