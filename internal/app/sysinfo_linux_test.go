//go:build linux && !android

package app

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLinuxGPUNamesFrom(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	// card0 with driver symlink + PCI_ID
	dev0 := filepath.Join(root, "card0", "device")
	if err := os.MkdirAll(dev0, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/sys/bus/pci/drivers/amdgpu", filepath.Join(dev0, "driver")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev0, "uevent"), []byte("DRIVER=amdgpu\nPCI_ID=1002:15BF\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// connector entry should be skipped
	conn := filepath.Join(root, "card0-DP-1", "device")
	if err := os.MkdirAll(conn, 0o755); err != nil {
		t.Fatal(err)
	}

	got := linuxGPUNamesFrom(root)
	want := []string{"amdgpu (1002:15BF)"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("linuxGPUNamesFrom = %v, want %v", got, want)
	}
}
