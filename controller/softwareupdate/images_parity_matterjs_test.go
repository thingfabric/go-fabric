// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package softwareupdate_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
)

// The image-store cases of matter.js's DclOtaUpdateServiceTest
// (packages/protocol/test/dcl/DclOtaUpdateServiceTest.ts at 2fc8945be) that
// the Images store has a counterpart for: the stored images
// checkForUpdate surfaces by isProduction, find, delete by filename, and
// the versions and modes it keeps side by side. An image matter.js
// downloads from a ledger is stored here in the mode its source names.

func image(t *testing.T, vid datatype.VendorID, pid uint16, version uint32) []byte {
	t.Helper()
	b, err := otaimage.Create(otaimage.CreateOptions{
		VendorID: vid, ProductID: pid, SoftwareVersion: version, SoftwareVersionString: "v" + string(rune('0'+version)) + ".0.0",
		Payload: bytes.Repeat([]byte{0x5A}, 512),
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func store(t *testing.T, imgs *softwareupdate.Images, vid datatype.VendorID, pid uint16, version, minApplicable uint32, mode softwareupdate.Mode) {
	t.Helper()
	info := &softwareupdate.UpdateInfo{VendorID: vid, ProductID: pid, SoftwareVersion: version, MinApplicable: minApplicable, MaxApplicable: version - 1}
	if _, err := imgs.Store(context.Background(), image(t, vid, pid, version), mode, info); err != nil {
		t.Fatal(err)
	}
}

func TestImagesStoredUpdatesParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	check := func(imgs *softwareupdate.Images, production bool) (softwareupdate.UpdateInfo, bool) {
		opts := softwareupdate.CheckOptions{Stored: softwareupdate.StoredModes(softwareupdate.ModeTest, softwareupdate.ModeLocal), Ledgers: softwareupdate.TestLedger}
		if production {
			opts = softwareupdate.CheckOptions{Stored: softwareupdate.StoredModes(), Ledgers: softwareupdate.ProductionLedger}
		}
		u, err := imgs.CheckForUpdate(ctx, 0xfff1, 0x8000, 2, opts)
		if err != nil && !errors.Is(err, dcl.ErrNotFound) {
			t.Fatal(err)
		}
		return u, err == nil
	}

	// DclOtaUpdateServiceTest.ts:420-469 at 2fc8945be
	t.Run("skips stored test-mode files when isProduction is true", func(t *testing.T) {
		t.Parallel()
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
		store(t, imgs, 0xfff1, 0x8000, 3, 2, softwareupdate.ModeTest)
		if u, ok := check(imgs, true); ok {
			t.Fatalf("a production check found %+v", u)
		}
		if u, ok := check(imgs, false); !ok || u.Source != dcl.SourceTest {
			t.Fatalf("a test check: %+v %v", u, ok)
		}
	})

	// DclOtaUpdateServiceTest.ts:471-522 at 2fc8945be
	t.Run("skips stored local-mode files when isProduction is true", func(t *testing.T) {
		t.Parallel()
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
		store(t, imgs, 0xfff1, 0x8000, 3, 2, softwareupdate.ModeLocal)
		if u, ok := check(imgs, true); ok {
			t.Fatalf("a production check found %+v", u)
		}
		if u, ok := check(imgs, false); !ok || u.Source != dcl.SourceLocal {
			t.Fatalf("a test check: %+v %v", u, ok)
		}
	})

	// DclOtaUpdateServiceTest.ts:524-563 at 2fc8945be
	t.Run("surfaces stored prod-mode files when isProduction is false", func(t *testing.T) {
		t.Parallel()
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
		store(t, imgs, 0xfff1, 0x8000, 3, 2, softwareupdate.ModeProd)
		if u, ok := check(imgs, false); !ok || u.Source != dcl.SourceProduction || u.SoftwareVersion != 3 {
			t.Fatalf("%+v %v", u, ok)
		}
	})

	// Go-only: the equal-version order of findApplicable
	// (DclOtaUpdateService.ts:394-407 at 2fc8945be; STORED_MODE_PRECEDENCE,
	// DclOtaUpdateService.ts:59 at 2fc8945be) through checkForUpdate, which
	// keeps the stored images' order on equal versions
	// (DclOtaUpdateService.ts:380-381 at 2fc8945be).
	t.Run("prefers a stored local, then a stored test image over a stored prod image of the same version", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			other softwareupdate.Mode
			want  dcl.Source
		}{
			{softwareupdate.ModeLocal, dcl.SourceLocal},
			{softwareupdate.ModeTest, dcl.SourceTest},
		} {
			imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
			store(t, imgs, 0xfff1, 0x8000, 3, 2, softwareupdate.ModeProd)
			store(t, imgs, 0xfff1, 0x8000, 3, 2, tc.other)
			u, err := imgs.CheckForUpdate(ctx, 0xfff1, 0x8000, 2, softwareupdate.CheckOptions{Stored: softwareupdate.StoredModes(softwareupdate.ModeTest, softwareupdate.ModeLocal)})
			ok := err == nil
			if !ok || u.Source != tc.want || u.SoftwareVersion != 3 {
				t.Fatalf("prod and %s at one version: %+v %v, want %s", tc.other, u, ok, tc.want)
			}
		}
	})
}

func TestImagesFindDeleteParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// DclOtaUpdateServiceTest.ts:948-1027 at 2fc8945be
	t.Run("lists all stored OTA images", func(t *testing.T) {
		t.Parallel()
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
		store(t, imgs, 0xfff1, 0x8000, 3, 2, softwareupdate.ModeProd)
		store(t, imgs, 0xfff1, 0x8001, 2, 1, softwareupdate.ModeProd)
		store(t, imgs, 0xfff2, 0x8000, 1, 0, softwareupdate.ModeTest)
		if n := len(findAll(t, imgs, softwareupdate.FindOptions{})); n != 3 {
			t.Fatalf("all: %d", n)
		}
		if n := len(findAll(t, imgs, softwareupdate.FindOptions{Products: softwareupdate.VendorProducts(0xfff1)})); n != 2 {
			t.Fatalf("vendor: %d", n)
		}
		if f := findAll(t, imgs, softwareupdate.FindOptions{Products: softwareupdate.OneProduct(0xfff1, 0x8000)}); len(f) != 1 || f[0].ProductID != 0x8000 {
			t.Fatalf("product: %+v", f)
		}
		if f := findAll(t, imgs, softwareupdate.FindOptions{Modes: softwareupdate.ModesOf(softwareupdate.ModeTest, softwareupdate.ModeLocal)}); len(f) != 1 || f[0].VendorID != 0xfff2 {
			t.Fatalf("test mode: %+v", f)
		}
	})

	// DclOtaUpdateServiceTest.ts:1029-1034 at 2fc8945be
	t.Run("returns empty array when no updates are stored", func(t *testing.T) {
		t.Parallel()
		if f := findAll(t, softwareupdate.NewImages(softwareupdate.ImagesConfig{}), softwareupdate.FindOptions{}); len(f) != 0 {
			t.Fatalf("%+v", f)
		}
	})

	// DclOtaUpdateServiceTest.ts:1036-1118 at 2fc8945be, without its local
	// image and the queries over all modes and by isProduction
	// (DclOtaUpdateServiceTest.ts:1082-1117).
	t.Run("filters by mode using new mode parameter", func(t *testing.T) {
		t.Parallel()
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
		store(t, imgs, 0xfff1, 0x8000, 3, 2, softwareupdate.ModeProd)
		store(t, imgs, 0xfff1, 0x8000, 3, 2, softwareupdate.ModeTest)
		for _, m := range []softwareupdate.Mode{softwareupdate.ModeProd, softwareupdate.ModeTest} {
			if f := findAll(t, imgs, softwareupdate.FindOptions{Modes: softwareupdate.ModesOf(m)}); len(f) != 1 || f[0].Mode != m {
				t.Fatalf("%s: %+v", m, f)
			}
		}
	})

	// DclOtaUpdateServiceTest.ts:1166-1179 at 2fc8945be
	t.Run("deletes specific OTA file by filename", func(t *testing.T) {
		t.Parallel()
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
		store(t, imgs, 0xfff1, 0x8000, 3, 2, softwareupdate.ModeProd)
		store(t, imgs, 0xfff1, 0x8001, 2, 1, softwareupdate.ModeProd)
		if n, err := imgs.Delete(ctx, softwareupdate.DeleteOptions{Filename: "fff1.8000.prod.3"}); err != nil || n != 1 {
			t.Fatalf("Delete = %d, %v, want 1", n, err)
		}
		if f := findAll(t, imgs, softwareupdate.FindOptions{}); len(f) != 1 || f[0].ProductID != 0x8001 {
			t.Fatalf("remaining %+v", f)
		}
	})

	// DclOtaUpdateServiceTest.ts:1523-1569 at 2fc8945be
	t.Run("stores multiple versions for same vid/pid/mode", func(t *testing.T) {
		t.Parallel()
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
		store(t, imgs, 0xfff1, 0x8000, 3, 2, softwareupdate.ModeProd)
		store(t, imgs, 0xfff1, 0x8000, 4, 3, softwareupdate.ModeProd)
		f := findAll(t, imgs, softwareupdate.FindOptions{Products: softwareupdate.OneProduct(0xfff1, 0x8000)})
		versions := make([]uint32, 0, len(f))
		for _, s := range f {
			versions = append(versions, s.SoftwareVersion)
		}
		slices.Sort(versions)
		if !slices.Equal(versions, []uint32{3, 4}) {
			t.Fatalf("versions %v", versions)
		}
	})

	// DclOtaUpdateServiceTest.ts:1571-1630 at 2fc8945be
	t.Run("stores files with three different modes", func(t *testing.T) {
		t.Parallel()
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
		for _, m := range []softwareupdate.Mode{softwareupdate.ModeProd, softwareupdate.ModeTest, softwareupdate.ModeLocal} {
			store(t, imgs, 0xfff1, 0x8000, 3, 2, m)
		}
		f := findAll(t, imgs, softwareupdate.FindOptions{Products: softwareupdate.OneProduct(0xfff1, 0x8000)})
		modes := make([]string, 0, len(f))
		for _, s := range f {
			modes = append(modes, string(s.Mode))
		}
		slices.Sort(modes)
		if !slices.Equal(modes, []string{"local", "prod", "test"}) {
			t.Fatalf("modes %v", modes)
		}
	})
}

// TestImagesStoreValidatesFileParity: Store verifies the whole file
// before it keeps it — a truncated image, or one whose payload does not
// match the header's digest, is refused with ErrOTA and not listed.
// matter.js's store checks the file too, after the write (#verifyUpdate,
// DclOtaUpdateService.ts:595 at 2fc8945be), and refuses the truncated one by
// its size (readPayloadSize, OtaImageReader.ts:257-260 at 2fc8945be). The
// header's digest it leaves to the later use of the image
// (calculateFullChecksum, OtaImageReader.ts:246-249 at 2fc8945be); Store
// checks it at once (BD-Matter-OtaImageDigestAtStore).
func TestImagesStoreValidatesFileParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	good := image(t, 0xfff1, 0x8000, 3)
	corrupt := slices.Clone(good)
	corrupt[len(corrupt)-1] ^= 0xFF
	for name, b := range map[string][]byte{"truncated": good[:len(good)-16], "corrupted payload": corrupt} {
		imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
		if _, err := imgs.Store(ctx, b, softwareupdate.ModeProd, nil); !errors.Is(err, softwareupdate.ErrOTA) {
			t.Errorf("%s image: Store error %v, want ErrOTA", name, err)
		}
		if l := findAll(t, imgs, softwareupdate.FindOptions{}); len(l) != 0 {
			t.Errorf("%s image stored: %v", name, l)
		}
	}
	imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{})
	if _, err := imgs.Store(ctx, good, softwareupdate.ModeProd, nil); err != nil {
		t.Fatalf("a valid image refused: %v", err)
	}
}

// TestImagesFilenameCaseParity: a designator in upper case is valid —
// matter.js's OTA_FILENAME_REGEX carries the `i` flag
// (DclOtaUpdateService.ts:61) — and its mode reads as the lower-case Mode.
func TestImagesFilenameCaseParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	blobs := &softwareupdate.MemoryBlobs{}
	if err := blobs.Put(ctx, "FFF1.8000.PROD.3", image(t, 0xfff1, 0x8000, 3)); err != nil {
		t.Fatal(err)
	}
	imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{Blobs: blobs})
	found := findAll(t, imgs, softwareupdate.FindOptions{Modes: softwareupdate.ModesOf(softwareupdate.ModeProd)})
	if len(found) != 1 || found[0].Filename != "FFF1.8000.PROD.3" || found[0].Mode != softwareupdate.ModeProd {
		t.Fatalf("Find %+v, want the upper-case prod image", found)
	}
	if n, err := imgs.Delete(ctx, softwareupdate.DeleteOptions{Filename: "FFF1.8000.PROD.3"}); err != nil || n != 1 {
		t.Fatalf("Delete of an upper-case designator = %d, %v", n, err)
	}
}

// findAll lists the stored images opts selects from a store that must be read
// whole.
func findAll(t *testing.T, imgs *softwareupdate.Images, opts softwareupdate.FindOptions) []softwareupdate.StoredImage {
	t.Helper()
	stored, err := imgs.Find(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}
