// Copyright 2026 MyDouyin Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"fmt"
	"testing"

	"douyin/internal/fq"
)

// #2100: 移出书架 shortens the shelf while the row clicked in is still drawn.
func TestFQShelfRemoveWhileDrawing2100(t *testing.T) {
	t.Parallel()
	a, tt := newFQTestApp(t, nil)
	f := a.ensureFQ()
	for i := range 2 {
		if _, err := f.svc.AddToShelf(fq.ShelfItem{BookID: fmt.Sprintf("731900000000000000%d", i), Title: fmt.Sprintf("书%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	a.switchMode(modeFanqie)
	a.fqSelectRoot(fqRootShelf)
	f.reloadLocal()
	tt.Frame()
	if err := tt.Click("移出书架"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(f.shelf) != 1 {
		t.Fatalf("%d books left, want 1", len(f.shelf))
	}
}
