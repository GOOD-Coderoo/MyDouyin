package media

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// fakeGstRegistry lays features out as GStreamer's registry cache does: the
// magic and version, then per feature its fixed-size record, its name and its
// type name, each string ending in a NUL (gstregistrychunks.c).
func fakeGstRegistry(features ...string) []byte {
	var b bytes.Buffer
	b.WriteString(gstRegistryMagic)
	b.Write(append([]byte("1.23.90"), make([]byte, 64-len("1.23.90"))...))
	for _, f := range features {
		b.Write([]byte{0x80, 0x01, 0, 0, 0x2c, 0, 0, 0})
		b.WriteString(f + "\x00")
		b.WriteString("GstElementFactory\x00")
	}
	return b.Bytes()
}

func TestGstRegistryFindsHardwareDecoders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		registry []byte
		want     hwDecoders
	}{
		{"VA-API HEVC and AV1", fakeGstRegistry("playbin", "vah265dec", "vah264dec", "vaav1dec"), hwDecoders{hevc: true, av1: true}},
		{"NVDEC HEVC", fakeGstRegistry("nvh265dec", "avdec_h265"), hwDecoders{hevc: true}},
		{"older vaapi plugin", fakeGstRegistry("vaapih265dec", "vaapiav1dec"), hwDecoders{hevc: true, av1: true}},
		{"software only", fakeGstRegistry("avdec_h265", "dav1ddec", "vah264dec"), hwDecoders{}},
		// A longer name holding a decoder's is not the decoder.
		{"names within names", fakeGstRegistry("xvah265dec", "my-vaav1dec"), hwDecoders{}},
		{"not a registry", []byte("vah265dec\x00vaav1dec\x00"), hwDecoders{}},
		{"empty", nil, hwDecoders{}},
	} {
		if got := hwDecodersFrom(gstRegistryHas(tc.registry)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// Vulkan's decoders count only once the user ranks them up for playbin.
func TestGstVulkanDecodersNeedARank(t *testing.T) {
	has := gstRegistryHas(fakeGstRegistry("vulkanh265dec", "vulkanav1dec"))
	for ranks, want := range map[string]hwDecoders{
		"":                                    {},
		"vulkanh265dec:MAX, vulkanav1dec:0":   {hevc: true},
		"vulkanh265dec:none,vulkanav1dec:300": {av1: true},
	} {
		t.Setenv("GST_PLUGIN_FEATURE_RANK", ranks)
		if got := hwDecodersFrom(has); got != want {
			t.Errorf("ranks %q: %+v, want %+v", ranks, got, want)
		}
	}
}

func TestGstInspectListingFindsHardwareDecoders(t *testing.T) {
	t.Parallel()
	va := "Plugin Details:\n  Name                     va\n\n  vah264dec: VA-API H.264 Decoder\n  vah265dec: VA-API H.265 Decoder\n  vaav1dec: VA-API AV1 Decoder\n\n  3 features:\n"
	if got := hwDecodersFrom(gstInspectHas(va)); got != (hwDecoders{hevc: true, av1: true}) {
		t.Fatalf("va listing: %+v", got)
	}
	if got := hwDecodersFrom(gstInspectHas("  vah264dec: VA-API H.264 Decoder\n")); got != (hwDecoders{}) {
		t.Fatalf("H.264-only listing: %+v", got)
	}
}

func TestGstRegistryPathFollowsGStreamer(t *testing.T) {
	t.Parallel()
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	for _, tc := range []struct {
		env    map[string]string
		goarch string
		want   string
	}{
		{map[string]string{"GST_REGISTRY_1_0": "/r1.bin", "GST_REGISTRY": "/r0.bin", "HOME": "/home/u"}, "amd64", "/r1.bin"},
		{map[string]string{"GST_REGISTRY": "/r0.bin", "HOME": "/home/u"}, "amd64", "/r0.bin"},
		{map[string]string{"XDG_CACHE_HOME": "/xdg", "HOME": "/home/u"}, "amd64", "/xdg/gstreamer-1.0/registry.x86_64.bin"},
		{map[string]string{"XDG_CACHE_HOME": "relative", "HOME": "/home/u"}, "arm64", "/home/u/.cache/gstreamer-1.0/registry.aarch64.bin"},
		{map[string]string{}, "amd64", ""},
	} {
		if got := gstRegistryPath(env(tc.env), tc.goarch); got != tc.want {
			t.Errorf("gstRegistryPath(%v, %s) = %q, want %q", tc.env, tc.goarch, got, tc.want)
		}
	}
}

func TestGstInspectHEVCSink(t *testing.T) {
	const sink = "  SINK template: 'sink'\n    Availability: Always\n    Capabilities:\n      video/x-h264\n"
	for _, tc := range []struct {
		out  string
		want bool
	}{
		{sink + "      video/x-h265\n", true},
		{sink, false},
		{sink + "      video/x-h265-extra\n", false},
		{sink + "  SRC template: 'src'\n    Capabilities:\n      video/x-h265\n", false},
		{"mppvideodec: Rockchip MPP video decoder\n", false},
	} {
		if got := gstInspectHEVCSink(tc.out); got != tc.want {
			t.Errorf("gstInspectHEVCSink(%q) = %v, want %v", tc.out, got, tc.want)
		}
	}
}

// #1929: a failure for want of decoders says which, and how to install them;
// another failure stays as it is.
func TestGstPlayErrorNamesMissingPlugins(t *testing.T) {
	t.Parallel()
	const mint = "NAME=\"Linux Mint\"\nID=linuxmint\nID_LIKE=\"ubuntu debian\"\n"
	stream, plugin := errors.New("video: Internal data stream error."), errors.New("video: Your GStreamer installation is missing a plug-in.")
	for _, tc := range []struct {
		name     string
		elements []string
		err      error
		release  string
		want     []string // in the message; nil for err itself
	}{
		{"a bare Mint", []string{"hlsdemux2", "qtdemux"}, stream, mint, []string{"H.264、HEVC、AAC", "sudo apt install gstreamer1.0-libav"}},
		{"Fedora", []string{"hlsdemux2"}, plugin, "ID=fedora\n", []string{"sudo dnf install"}},
		{"Manjaro", []string{"hlsdemux2"}, plugin, "ID=manjaro\nID_LIKE=arch\n", []string{"sudo pacman -S gst-libav"}},
		{"no HEVC alone", []string{"hlsdemux", "avdec_h264", "avdec_aac"}, stream, mint, nil},
		{"no HEVC, and it says so", []string{"hlsdemux", "avdec_h264", "avdec_aac"}, plugin, mint, []string{"系统缺少 HEVC 的"}},
		{"everything there", []string{"hlsdemux", "nvh264dec", "nvh265dec", "faad"}, stream, mint, nil},
	} {
		missing, vital := gstMissing(gstRegistryHas(fakeGstRegistry(tc.elements...)))
		got := gstPlayError(tc.err, missing, vital, tc.release)
		if tc.want == nil {
			if got != tc.err {
				t.Errorf("%s: %v, want the error itself", tc.name, got)
			}
			continue
		}
		if !errors.Is(got, ErrMissingPlugin) {
			t.Errorf("%s: %v is no ErrMissingPlugin", tc.name, got)
		}
		for _, w := range append(tc.want, tc.err.Error()) {
			if !strings.Contains(got.Error(), w) {
				t.Errorf("%s: %q lacks %q", tc.name, got, w)
			}
		}
	}
}
