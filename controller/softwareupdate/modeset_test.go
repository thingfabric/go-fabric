// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"context"
	"slices"
	"testing"
)

// TestModeSet (#708): a set built by StoredModes always holds prod, the
// zero value holds no mode, and sets compare with ==.
func TestModeSet(t *testing.T) {
	t.Parallel()
	var zero ModeSet
	if zero.Has(ModeProd) || zero.Modes() != nil || zero.String() != "{}" {
		t.Fatalf("zero value %v holds modes", zero)
	}
	if got := StoredModes(); got == zero || !slices.Equal(got.Modes(), []Mode{ModeProd}) {
		t.Fatalf("StoredModes() = %v, want {prod}", got)
	}
	if got := StoredModes(ModeLocal, ModeTest, ModeLocal); got != StoredModes(ModeTest, ModeLocal) ||
		!slices.Equal(got.Modes(), []Mode{ModeProd, ModeTest, ModeLocal}) || got.String() != "{prod,test,local}" {
		t.Fatalf("StoredModes(local, test, local) = %v", got)
	}
	if got := StoredModes("other"); got != StoredModes() || got.Has("other") {
		t.Fatalf("an unknown mode changed the set: %v", got)
	}
	if a, b := (CheckOptions{StoredModes: StoredModes(ModeLocal)}), (CheckOptions{StoredModes: StoredModes(ModeLocal)}); a != b {
		t.Fatal("CheckOptions are not comparable")
	}
}

// TestImagesCheckForUpdateStoredModes (#708): CheckForUpdate considers the
// stored images of the modes StoredModes names, prod always, whatever
// IsProduction says; the zero value selects by IsProduction — prod only
// for true, every mode for false and nil.
func TestImagesCheckForUpdateStoredModes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	imgs := NewImages(ImagesConfig{Logger: quietLog()})
	for v, mode := range map[uint32]Mode{2: ModeProd, 3: ModeTest, 4: ModeLocal} {
		if _, err := imgs.Store(ctx, createOtaImage(t, 0xfff1, 0x8000, v), mode, nil); err != nil {
			t.Fatal(err)
		}
	}
	yes, no := true, false
	for _, tc := range []struct {
		name         string
		modes        ModeSet
		isProduction *bool
		want         []uint32
	}{
		{"zero value, IsProduction nil: every mode", 0, nil, []uint32{2, 3, 4}},
		{"zero value, IsProduction false: every mode", 0, &no, []uint32{2, 3, 4}},
		{"zero value, IsProduction true: prod only", 0, &yes, []uint32{2}},
		{"prod only", StoredModes(), nil, []uint32{2}},
		{"prod and test", StoredModes(ModeTest), nil, []uint32{2, 3}},
		{"prod and local", StoredModes(ModeLocal), nil, []uint32{2, 4}},
		{"every mode", StoredModes(ModeTest, ModeLocal), nil, []uint32{2, 3, 4}},
		{"prod and local, IsProduction true", StoredModes(ModeLocal), &yes, []uint32{2, 4}},
		{"prod only, IsProduction true", StoredModes(), &yes, []uint32{2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []uint32
			for _, v := range []uint32{2, 3, 4} {
				opts := CheckOptions{IncludeStored: true, IsProduction: tc.isProduction, StoredModes: tc.modes, Target: &v}
				if u, ok := found(imgs.CheckForUpdate(ctx, 0xfff1, 0x8000, 1, opts)); ok && u.SoftwareVersion == v {
					got = append(got, v)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("considered versions %v, want %v", got, tc.want)
			}
			u, ok := found(imgs.CheckForUpdate(ctx, 0xfff1, 0x8000, 1, CheckOptions{IncludeStored: true, IsProduction: tc.isProduction, StoredModes: tc.modes}))
			if !ok || u.SoftwareVersion != tc.want[len(tc.want)-1] {
				t.Fatalf("the update %+v %v, want version %d", u, ok, tc.want[len(tc.want)-1])
			}
		})
	}
}
