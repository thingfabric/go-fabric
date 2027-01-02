// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package smalldisk

import (
	"os"
	"path/filepath"
	"testing"
)

// A fill refuses every directory that is not the top of a small file system of its
// own, before it writes. The limit here is a few KiB, so that a check that let one
// through would cost no more than that.
func TestFillRefusesWhatIsNoSmallDisk(t *testing.T) {
	const limit = 4 << 10
	ordinary := t.TempDir()
	t.Chdir(ordinary)
	for _, dir := range []string{"", ".", "sub", ordinary, "/", "/System/Volumes/Data", filepath.Join(ordinary, "missing")} {
		if err := fill(dir, limit); err == nil {
			t.Errorf("fill(%q) reported success", dir)
		}
	}
	if left, err := os.ReadDir(ordinary); err != nil || len(left) != 0 {
		t.Errorf("the directory holds %v, %v", left, err)
	}
}

// A disk is full after Fill and has room after Free, and a fill ends at its limit
// where the disk takes more.
func TestFillTakesEveryBlock(t *testing.T) {
	d := New(t)
	block := make([]byte, 1<<16)
	if err := fill(d.Dir, 4<<10); err == nil {
		t.Error("a fill that ended at its limit reported a full disk")
	}
	if left, err := os.ReadDir(d.Dir); err != nil {
		t.Error(err)
	} else {
		for _, e := range left {
			if e.Name() == ballast {
				t.Error("the ballast of the fill that failed is left")
			}
		}
	}
	d.Fill()
	if err := os.WriteFile(filepath.Join(d.Dir, "more"), block, 0o600); err == nil {
		t.Error("the full disk took a file")
	}
	d.Free()
	if err := os.WriteFile(filepath.Join(d.Dir, "more"), block, 0o600); err != nil {
		t.Error(err)
	}
}
