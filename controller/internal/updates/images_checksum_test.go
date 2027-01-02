// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// TestManagerOffersOnlyServableStoredImages: the provider's candidates
// (UpdateExistsFor) are the stored images the store serves — a stored
// prod image not bound to a ledger checksum does not mask a lower one the
// host stored; AllowUnverifiedLedgerImages admits it as the store does.
func TestManagerOffersOnlyServableStoredImages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, admit := range []bool{false, true} {
		blobs := &softwareupdate.MemoryBlobs{}
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{Blobs: blobs, Logger: quietLog(), AllowUnverifiedLedgerImages: admit})
		if _, err := imgs.Store(ctx, createOtaImage(t, 0xfff1, 0x8000, 3), softwareupdate.ModeProd, nil); err != nil {
			t.Fatal(err)
		}
		if err := blobs.Put(ctx, "fff1.8000.prod.4", createOtaImage(t, 0xfff1, 0x8000, 4)); err != nil {
			t.Fatal(err)
		}
		r := newManagerRig(t, func(c *Config) { c.Images = imgs })
		candidates, unread, err := r.m.storedCandidates(ctx, 0xfff1, 0x8000, 2)
		if err != nil || len(unread) != 0 {
			t.Fatalf("unread %v, %v", unread, err)
		}
		got := make([]uint32, 0, len(candidates))
		for _, c := range candidates {
			got = append(got, c.SoftwareVersion)
		}
		want := []uint32{3}
		if admit {
			want = []uint32{4, 3}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("AllowUnverifiedLedgerImages %v: candidates %v; want %v", admit, got, want)
		}
	}
}
