//go:build !windows && !darwin

package app

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// osVersion is the distribution's name from os-release, as Linux reports
// it.
func osVersion() string {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return runtime.GOOS
}

// gpuNames reports Linux DRM GPU drivers (e.g. "amdgpu (1002:15BF)") for
// diagnostics.
func gpuNames() []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	return linuxGPUNamesFrom("/sys/class/drm")
}

func linuxGPUNamesFrom(drmRoot string) []string {
	cards, err := filepath.Glob(filepath.Join(drmRoot, "card*"))
	if err != nil || len(cards) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, card := range cards {
		base := filepath.Base(card)
		if strings.Contains(base, "-") {
			continue // skip connector entries like card0-DP-1
		}
		dev := filepath.Join(card, "device")
		driverPath, err := os.Readlink(filepath.Join(dev, "driver"))
		if err != nil {
			continue
		}
		name := filepath.Base(driverPath)
		if name == "" {
			continue
		}
		if pciID := readLinuxDRMField(filepath.Join(dev, "uevent"), "PCI_ID="); pciID != "" {
			name += " (" + pciID + ")"
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func readLinuxDRMField(path, prefix string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func gpuIDs() []string { return nil }

func processResources() string { return goAndPlayerResources() }

func displayDiagnostics() []string { return nil }
