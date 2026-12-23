// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"context"
	"math"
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
	if a, b := (CheckOptions{Stored: StoredModes(ModeLocal)}), (CheckOptions{Stored: StoredModes(ModeLocal)}); a != b {
		t.Fatal("CheckOptions are not comparable")
	}
}

// TestImagesCheckForUpdateStoredModes (#708): an update check considers the
// stored images of the modes it names, prod always, whatever ledger it
// asks; without a mode it considers none.
func TestImagesCheckForUpdateStoredModes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	imgs := NewImages(ImagesConfig{Logger: quietLog()})
	for v, mode := range map[uint32]Mode{2: ModeProd, 3: ModeTest, 4: ModeLocal} {
		if _, err := imgs.Store(ctx, createOtaImage(t, 0xfff1, 0x8000, v), mode, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		opts CheckOptions
		want []uint32
	}{
		{"zero value: no stored image", CheckOptions{}, nil},
		{"prod only", CheckOptions{Stored: StoredModes()}, []uint32{2}},
		{"prod and test", CheckOptions{Stored: StoredModes(ModeTest)}, []uint32{2, 3}},
		{"prod and local", CheckOptions{Stored: StoredModes(ModeLocal)}, []uint32{2, 4}},
		{"every mode", CheckOptions{Stored: StoredModes(ModeTest, ModeLocal)}, []uint32{2, 3, 4}},
		{"a set without prod", CheckOptions{Stored: ModesOf(ModeTest)}, []uint32{2, 3}},
		{"prod and local, the production ledger", CheckOptions{Stored: StoredModes(ModeLocal), Ledgers: ProductionLedger}, []uint32{2, 4}},
		{"prod only, the test ledger", CheckOptions{Stored: StoredModes(), Ledgers: TestLedger}, []uint32{2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []uint32
			for _, v := range []uint32{2, 3, 4} {
				if u, ok := found(imgs.CheckForVersion(ctx, 0xfff1, 0x8000, 1, v, tc.opts)); ok && u.SoftwareVersion == v {
					got = append(got, v)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("considered versions %v, want %v", got, tc.want)
			}
			u, ok := found(imgs.CheckForUpdate(ctx, 0xfff1, 0x8000, 1, tc.opts))
			if ok != (len(tc.want) > 0) || (ok && u.SoftwareVersion != tc.want[len(tc.want)-1]) {
				t.Fatalf("the update %+v %v, want the highest of %v", u, ok, tc.want)
			}
		})
	}
}

// TestImageNames: a stored image's file name reads back as what it was
// written from, in any case, and no other name reads as one.
func TestImageNames(t *testing.T) {
	t.Parallel()
	n := imageName{vendor: 0xFFF1, product: 0x8000, mode: ModeTest, version: 4294967295}
	if got := n.String(); got != "fff1.8000.test.4294967295" {
		t.Errorf("name %q", got)
	}
	for file, want := range map[string]imageName{
		"fff1.8000.test.4294967295":  n,
		"0FFF1.8000.TEST.4294967295": n,
		// Past the fields: an image of no product.
		"ffffffffffffffffffff.1.prod.3": {vendor: math.MaxUint64, product: 1, mode: ModeProd, version: 3},
	} {
		if got, ok := parseImageName(file); !ok || got != want {
			t.Errorf("%s reads as %+v, %v; want %+v", file, got, ok, want)
		}
	}
	for _, file := range []string{"", "fff1.8000.test.1.meta", "fff1.8000.test.1.origin", "fff1/8000/test/1", "fff1.8000.other.1", "xyz.1.prod.1", "1.1.prod.-1", "1.1.prod.1.1"} {
		if got, ok := parseImageName(file); ok {
			t.Errorf("%q reads as %+v", file, got)
		}
	}
}

// TestProducts: what each selection holds; the zero value is every
// product.
func TestProducts(t *testing.T) {
	t.Parallel()
	mine, sibling, other := imageName{vendor: 1, product: 2}, imageName{vendor: 1, product: 3}, imageName{vendor: 2, product: 2}
	for _, tc := range []struct {
		name string
		p    Products
		want []imageName
	}{
		{"every product", Products{}, []imageName{mine, sibling, other}},
		{"a vendor's", VendorProducts(1), []imageName{mine, sibling}},
		{"one", OneProduct(1, 2), []imageName{mine}},
		{"product 0 is a product", OneProduct(1, 0), nil},
	} {
		var got []imageName
		for _, n := range []imageName{mine, sibling, other} {
			if tc.p.has(n) {
				got = append(got, n)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
