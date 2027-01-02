// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestImagesTrim: beyond its total size the store gives up ledger images of
// products nobody needs, and no other: neither a needed one nor one the host
// stored, local or not.
func TestImagesTrim(t *testing.T) {
	t.Parallel()
	const ledgerNeeded, ledgerOther, ledgerThird, hostProd, hostLocal = 0x8000, 0x8001, 0x8002, 0x8003, 0x8004
	size := int64(len(createOtaImage(t, 0xfff1, ledgerNeeded, 3)))
	for name, tc := range map[string]struct {
		limit   int64
		removed int
	}{
		"within the size":            {5 * size, 0},
		"one too many":               {4 * size, 1},
		"more than what may go":      {size, 2},
		"no bound":                   {-1, 0},
		"the default for these five": {0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			i := NewImages(ImagesConfig{Logger: quietLog(), MaxTotalSize: tc.limit})
			for _, pid := range []uint16{ledgerNeeded, ledgerOther, ledgerThird} {
				img := createOtaImage(t, 0xfff1, pid, 3)
				info := withChecksum(ledgerUpdate("https://ledger.example/ota", 0xfff1, pid, 3, len(img), 0), img)
				if _, err := i.Store(ctx, img, ModeProd, &info); err != nil {
					t.Fatal(err)
				}
			}
			for pid, mode := range map[uint16]Mode{hostProd: ModeProd, hostLocal: ModeLocal} {
				if _, err := i.Store(ctx, createOtaImage(t, 0xfff1, pid, 3), mode, nil); err != nil {
					t.Fatal(err)
				}
			}
			removed, err := i.Trim(ctx, func(_ datatype.VendorID, pid uint16) bool { return pid == ledgerNeeded })
			if err != nil || removed != tc.removed {
				t.Fatalf("Trim = %d, %v, want %d removed", removed, err, tc.removed)
			}
			stored := findAll(t, i, FindOptions{})
			left := make([]uint16, 0, len(stored))
			for _, st := range stored {
				left = append(left, st.ProductID)
			}
			for _, pid := range []uint16{ledgerNeeded, hostProd, hostLocal} {
				if !slices.Contains(left, pid) {
					t.Errorf("the image of product %04x is gone, left %04x", pid, left)
				}
			}
			if len(left) != 5-tc.removed {
				t.Errorf("%d images left, want %d", len(left), 5-tc.removed)
			}
		})
	}
}
