// Package wholeframes has mygo draw each frame whole where NVIDIA's overlay
// is installed (#2013).
//
// mygo draws only what changed and has DXGI keep the rest of the last frame
// (Present1 with dirty rectangles). A driver filter, as sharpening or
// contrast, changes the buffer as it is presented, so what is kept is
// filtered again at each frame, until text and pictures are all black, white
// and neon. A frame drawn whole is filtered once.
//
// mygo reads MYGO_PARTIAL as its packages initialize. Go initializes
// packages whose imports are ready in the order of their paths, so this one,
// under douyin/ and importing only the standard library, comes before
// github.com/egoist/mygo.
package wholeframes

import (
	"os"
	"path/filepath"
)

func init() {
	if _, set := os.LookupEnv("MYGO_PARTIAL"); set {
		return
	}
	// The overlay's DLL, which it loads into programs that draw with Direct3D.
	if _, err := os.Stat(filepath.Join(os.Getenv("SystemRoot"), "System32", "nvspcap64.dll")); err == nil {
		os.Setenv("MYGO_PARTIAL", "0")
	}
}
