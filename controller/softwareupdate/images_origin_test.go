// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/dcl"
)

// TestUpdateInfoKeepsItsOrigin: the rules an update is under do not follow a
// Source changed after it was made, and an UpdateInfo a host put together
// itself takes the ledger's rules: a production image that is not bound to a
// checksum is refused.
func TestUpdateInfoKeepsItsOrigin(t *testing.T) {
	t.Parallel()
	img := createOtaImage(t, 0xfff1, 0x8000, 3)
	blobs := &MemoryBlobs{}
	imgs := NewImages(ImagesConfig{Blobs: blobs, Logger: quietLog()})
	if err := blobs.Put(t.Context(), "fff1.8000.prod.3", img); err != nil {
		t.Fatal(err)
	}
	stored := findAll(t, imgs, FindOptions{})
	if len(stored) != 1 {
		t.Fatalf("stored %+v, want the one image", stored)
	}
	for name, info := range map[string]UpdateInfo{
		"stored":               storedUpdate(stored[0]),
		"put together by hand": {VendorID: 0xfff1, ProductID: 0x8000, SoftwareVersion: 3, Source: dcl.SourceProduction},
	} {
		if _, err := imgs.DownloadUpdate(t.Context(), info, false); !errors.Is(err, ErrOTA) || !strings.Contains(err.Error(), "not bound to a ledger checksum") {
			t.Errorf("%s: %v, want the image refused as unbound", name, err)
		}
	}
	host, err := UpdateInfoFromImage(bytes.NewReader(img), LocalImageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	host.Source = "unknown"
	if why, err := imgs.unboundReason(t.Context(), "fff1.8000.prod.3", host); why != "" || err != nil {
		t.Errorf("the host's own image with another Source: %s, %v", why, err)
	}
}

// TestUpdateInfoOfAHostNamesItsLocalImage: an UpdateInfo a host put together
// itself with the local Source reuses the stored local image, which needs no
// checksum, and cannot be downloaded without one.
func TestUpdateInfoOfAHostNamesItsLocalImage(t *testing.T) {
	t.Parallel()
	imgs := NewImages(ImagesConfig{Ledger: hostLedger(0), Logger: quietLog()})
	info := UpdateInfo{VendorID: 0xfff1, ProductID: 0x8000, SoftwareVersion: 3, Source: dcl.SourceLocal}
	if _, err := imgs.DownloadUpdate(t.Context(), info, false); !errors.Is(err, ErrOTA) || !strings.Contains(err.Error(), "no download URL") {
		t.Errorf("without a stored image: %v, want no download URL", err)
	}
	if _, err := imgs.Store(t.Context(), createOtaImage(t, 0xfff1, 0x8000, 3), ModeLocal, nil); err != nil {
		t.Fatal(err)
	}
	if name, err := imgs.DownloadUpdate(t.Context(), info, false); err != nil || name != "fff1.8000.local.3" {
		t.Errorf("DownloadUpdate = %q, %v; want the stored local image", name, err)
	}
}

// TestLocalImageMaxApplicable: without a bound in the header and the options an
// image applies below its version; version 0 is a bound like any other.
func TestLocalImageMaxApplicable(t *testing.T) {
	t.Parallel()
	img := createOtaImage(t, 0xfff1, 0x8000, 3)
	for _, c := range []struct {
		bound VersionBound
		want  uint32
	}{{VersionBound{}, 2}, {UpTo(0), 0}, {UpTo(7), 7}} {
		u, err := UpdateInfoFromImage(bytes.NewReader(img), LocalImageOptions{MaxApplicable: c.bound})
		if err != nil || u.MaxApplicable != c.want {
			t.Errorf("%+v: MaxApplicable %d, %v; want %d", c.bound, u.MaxApplicable, err, c.want)
		}
	}
}

// TestReleaseNotesOfAnImageHeaderAreAWebURL: the release notes an image's
// header names are an http or https URL, or cleared.
func TestReleaseNotesOfAnImageHeaderAreAWebURL(t *testing.T) {
	t.Parallel()
	for url, want := range map[string]string{"https://example.com/notes": "https://example.com/notes", "javascript:alert(1)": ""} {
		img, err := otaimage.Create(otaimage.CreateOptions{
			VendorID: 0xfff1, ProductID: 0x8000, SoftwareVersion: 3, SoftwareVersionString: "v3", ReleaseNotesURL: &url, Payload: []byte{1},
		})
		if err != nil {
			t.Fatal(err)
		}
		u, err := UpdateInfoFromImage(bytes.NewReader(img), LocalImageOptions{})
		if err != nil || u.ReleaseNotesURL != want {
			t.Errorf("release notes %q read as %q (%v), want %q", url, u.ReleaseNotesURL, err, want)
		}
	}
}
