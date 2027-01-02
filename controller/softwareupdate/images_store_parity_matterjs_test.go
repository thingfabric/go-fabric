// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package softwareupdate

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
)

// The image-store cases of matter.js's DclOtaUpdateServiceTest
// (packages/protocol/test/dcl/DclOtaUpdateServiceTest.ts at 2fc8945be) that
// need the store's own download, delete patterns, recorded specification
// versions and offline refusals. matter.js's fetchMock is an httptest
// server here: its request log is the fetch call log, and a ledger record
// pointing at it is the DeviceSoftwareVersionModelDclSchemaWithSource the
// cases pass. A service is online with a ledger (hostLedger: a
// dcl.OTAVersions whose ledger lookups fail in the process, so only
// downloads reach the network) and offline
// without one (ImagesConfig.Ledger, matter.js's offline option).

// fetchMock serves OTA images and records every request.
type fetchMock struct {
	srv   *httptest.Server
	mu    sync.Mutex
	files map[string][]byte
	calls []string
}

func newFetchMock(t *testing.T) *fetchMock {
	t.Helper()
	f := &fetchMock{files: map[string][]byte{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.URL.Path)
		b, ok := f.files[r.URL.Path]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// add serves b at path and returns its URL (fetchMock.addResponse).
func (f *fetchMock) add(path string, b []byte) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = b
	return f.srv.URL + path
}

func (f *fetchMock) url(path string) string { return f.srv.URL + path }

// callLog is fetchMock.getCallLog: the paths fetched so far.
func (f *fetchMock) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// createOtaImage is dcl-ota-test-helpers.ts createOtaImage.
func createOtaImage(t *testing.T, vid datatype.VendorID, pid uint16, version uint32) []byte {
	t.Helper()
	b, err := otaimage.Create(otaimage.CreateOptions{
		VendorID: vid, ProductID: pid, SoftwareVersion: version, SoftwareVersionString: fmt.Sprintf("v%d.0.0", version),
		Payload: bytes.Repeat([]byte{0xA5}, 256),
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ledgerUpdate is an update of the production ledger whose image is at url —
// the cases' updateInfo literals (DclOtaUpdateServiceTest.ts:780-793 at
// 2fc8945be and DclOtaUpdateServiceTest.ts:1857-1871, for two).
func ledgerUpdate(url string, vid datatype.VendorID, pid uint16, version uint32, size int, spec uint32) UpdateInfo {
	v := dcl.SoftwareVersion{
		VID: vid, PID: pid, SoftwareVersion: version, SoftwareVersionString: fmt.Sprintf("v%d.0.0", version),
		CDVersionNumber: 1, SoftwareVersionValid: true, OTAURL: url, OTAFileSize: uint64(size), //nolint:gosec // a test image
		MinApplicableSoftwareVersion: version - 1, MaxApplicableSoftwareVersion: version - 1, SpecificationVersion: spec,
	}
	return UpdateInfo{
		VendorID: vid, ProductID: pid, SoftwareVersion: version, SoftwareVersionString: v.SoftwareVersionString,
		MinApplicable: version - 1, MaxApplicable: version - 1, SpecificationVersion: spec, Source: dcl.SourceProduction, origin: originLedger, record: v,
	}
}

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// onlineImages is an online store. The ported cases' ledger records
// carry no checksum (ledgerUpdate), which the store admits only under
// AllowUnverifiedLedgerImages.
func onlineImages(b Blobs) *Images {
	return NewImages(ImagesConfig{Blobs: b, Ledger: hostLedger(0), Logger: quietLog(), AllowUnverifiedLedgerImages: true})
}

// noLedgerHost is the ledger host of hostLedger: a request to it fails
// without leaving the process.
const noLedgerHost = "ledger.test"

// hostLedger is an online ledger that asks none (each lookup fails and
// finds nothing) and downloads through a host client, as a host's
// dcl.Client.HTTPClient: one that trusts the fetchMock's TLS server.
// Every httptest TLS server presents the same certificate
// (net/http/httptest/server.go:349 at go1.27.4, testcert.LocalhostCert),
// so one server's certificate trusts them all.
func hostLedger(maxImageSize int64) *dcl.OTAVersions {
	return &dcl.OTAVersions{
		Client:       &dcl.Client{BaseURL: "https://" + noLedgerHost, HTTPClient: &http.Client{Transport: hostTransport()}},
		TestClient:   &dcl.Client{BaseURL: "https://" + noLedgerHost, HTTPClient: &http.Client{Transport: hostTransport()}},
		MaxImageSize: maxImageSize,
	}
}

var hostTransport = sync.OnceValue(func() http.RoundTripper {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return noLedger{&http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
})

// noLedger fails every request to noLedgerHost and passes the rest on.
type noLedger struct{ http.RoundTripper }

func (n noLedger) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == noLedgerHost {
		return nil, errors.New("no ledger in this test")
	}
	return n.RoundTripper.RoundTrip(req)
}

// offlineImages is an offline store, admitting the ported cases' records
// as onlineImages does.
func offlineImages(b Blobs) *Images {
	return NewImages(ImagesConfig{Blobs: b, Logger: quietLog(), AllowUnverifiedLedgerImages: true})
}

func filenames(st []StoredImage) []string {
	out := make([]string, 0, len(st))
	for _, s := range st {
		out = append(out, s.Filename)
	}
	return out
}

func hasBlob(t *testing.T, b Blobs, name string) bool {
	t.Helper()
	_, err := b.Get(context.Background(), name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func mustDownload(t *testing.T, imgs *Images, info UpdateInfo, force bool) string {
	t.Helper()
	name, err := imgs.DownloadUpdate(context.Background(), info, force)
	if err != nil {
		t.Fatalf("DownloadUpdate(force=%v): %v", force, err)
	}
	return name
}

func TestImagesDownloadUpdateParity(t *testing.T) {
	t.Parallel()

	// DclOtaUpdateServiceTest.ts:777-815 at 2fc8945be
	t.Run("reuses existing valid OTA file instead of re-downloading", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		img := createOtaImage(t, 0xfff1, 0x8000, 3)
		info := ledgerUpdate(f.add("/ota-v3.bin", img), 0xfff1, 0x8000, 3, len(img), 0)
		imgs := onlineImages(nil)
		first := mustDownload(t, imgs, info, true)
		second := mustDownload(t, imgs, info, false)
		if first != second || first != "fff1.8000.prod.3" {
			t.Fatalf("designators %q and %q", first, second)
		}
		if got := f.callLog(); len(got) != 1 {
			t.Fatalf("call log %v, want the first download only", got)
		}
	})

	// DclOtaUpdateServiceTest.ts:1269-1305 at 2fc8945be
	t.Run("re-downloads file when force is true", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		img := createOtaImage(t, 0xfff1, 0x8000, 3)
		info := ledgerUpdate(f.add("/ota-v3.bin", img), 0xfff1, 0x8000, 3, len(img), 0)
		imgs := onlineImages(nil)
		mustDownload(t, imgs, info, false)
		after := len(f.callLog())
		mustDownload(t, imgs, info, false)
		if n := len(f.callLog()); n != after {
			t.Fatalf("%d fetches after a second download without force, want %d", n, after)
		}
		mustDownload(t, imgs, info, true)
		if n := len(f.callLog()); n <= after {
			t.Fatalf("%d fetches after a forced download, want more than %d", n, after)
		}
	})
}

// deleteFixture is the delete cases' beforeEach
// (DclOtaUpdateServiceTest.ts:1122-1164 at 2fc8945be): two prod images of
// vendor fff1, products 8000 (v3) and 8001 (v2).
func deleteFixture(t *testing.T) (*Images, *MemoryBlobs, *fetchMock) {
	t.Helper()
	f := newFetchMock(t)
	b := &MemoryBlobs{}
	imgs := onlineImages(b)
	img1 := createOtaImage(t, 0xfff1, 0x8000, 3)
	img2 := createOtaImage(t, 0xfff1, 0x8001, 2)
	mustDownload(t, imgs, ledgerUpdate(f.add("/ota1.bin", img1), 0xfff1, 0x8000, 3, len(img1), 0), true)
	mustDownload(t, imgs, ledgerUpdate(f.add("/ota2.bin", img2), 0xfff1, 0x8001, 2, len(img2), 0), true)
	return imgs, b, f
}

func TestImagesDeleteParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	vendor, product := datatype.VendorID(0xfff1), uint16(0x8000)
	remainingIs8001 := func(t *testing.T, imgs *Images) {
		t.Helper()
		if r := findAll(t, imgs, FindOptions{}); len(r) != 1 || r[0].ProductID != 0x8001 {
			t.Fatalf("remaining %+v, want the 8001 image", r)
		}
	}

	// DclOtaUpdateServiceTest.ts:1181-1189 at 2fc8945be
	t.Run("deletes specific product file", func(t *testing.T) {
		t.Parallel()
		imgs, _, _ := deleteFixture(t)
		if _, err := imgs.Delete(ctx, DeleteOptions{Products: OneProduct(vendor, product), Modes: ModesOf(ModeProd)}); err != nil {
			t.Fatal(err)
		}
		remainingIs8001(t, imgs)
	})

	// DclOtaUpdateServiceTest.ts:1191-1199 at 2fc8945be
	t.Run("deletes all files for a vendor", func(t *testing.T) {
		t.Parallel()
		imgs, _, _ := deleteFixture(t)
		if n, err := imgs.Delete(ctx, DeleteOptions{Products: VendorProducts(vendor), Modes: ModesOf(ModeProd)}); err != nil || n != 2 {
			t.Fatalf("Delete = %d, %v, want 2", n, err)
		}
		if r := findAll(t, imgs, FindOptions{}); len(r) != 0 {
			t.Fatalf("remaining %+v", r)
		}
	})

	// DclOtaUpdateServiceTest.ts:1201-1205 at 2fc8945be
	t.Run("does not throw error when file not found with correct pattern", func(t *testing.T) {
		t.Parallel()
		imgs, _, _ := deleteFixture(t)
		if n, err := imgs.Delete(ctx, DeleteOptions{Filename: "0.0.test.1"}); err != nil || n != 0 {
			t.Fatalf("Delete = %d, %v, want 0", n, err)
		}
	})

	// DclOtaUpdateServiceTest.ts:1207-1211 at 2fc8945be
	t.Run("throws error when file not found with invalid pattern", func(t *testing.T) {
		t.Parallel()
		imgs, _, _ := deleteFixture(t)
		if _, err := imgs.Delete(ctx, DeleteOptions{Filename: "nonexistent"}); !errors.Is(err, ErrOTA) || !strings.Contains(err.Error(), "invalid OTA filename format") {
			t.Fatalf("Delete = %v", err)
		}
	})

	// DclOtaUpdateServiceTest.ts:1213-1217 at 2fc8945be
	t.Run("throws no error when specific product not found", func(t *testing.T) {
		t.Parallel()
		imgs, _, _ := deleteFixture(t)
		other := uint16(0x9999)
		if n, err := imgs.Delete(ctx, DeleteOptions{Products: OneProduct(vendor, other), Modes: ModesOf(ModeProd)}); err != nil || n != 0 {
			t.Fatalf("Delete = %d, %v, want 0", n, err)
		}
	})

	// DclOtaUpdateServiceTest.ts:1219-1228 at 2fc8945be
	t.Run("deletes specific version by filename", func(t *testing.T) {
		t.Parallel()
		imgs, _, _ := deleteFixture(t)
		if n, err := imgs.Delete(ctx, DeleteOptions{Filename: "fff1.8000.prod.3"}); err != nil || n != 1 {
			t.Fatalf("Delete = %d, %v, want 1", n, err)
		}
		remainingIs8001(t, imgs)
	})

	// DclOtaUpdateServiceTest.ts:1230-1265 at 2fc8945be
	t.Run("deletes all versions for a mode", func(t *testing.T) {
		t.Parallel()
		imgs, _, f := deleteFixture(t)
		img4 := createOtaImage(t, 0xfff1, 0x8000, 4)
		mustDownload(t, imgs, ledgerUpdate(f.add("/ota4.bin", img4), 0xfff1, 0x8000, 4, len(img4), 0), true)
		if r := findAll(t, imgs, FindOptions{}); len(r) != 3 {
			t.Fatalf("stored %v, want 3", filenames(r))
		}
		if n, err := imgs.Delete(ctx, DeleteOptions{Products: OneProduct(vendor, product), Modes: ModesOf(ModeProd)}); err != nil || n != 2 {
			t.Fatalf("Delete = %d, %v, want 2", n, err)
		}
		remainingIs8001(t, imgs)
	})

	// delete's own contract (DclOtaUpdateService.ts:1266-1268 at 2fc8945be): a
	// pattern without the vendor is refused; and a product narrows a delete
	// without a mode too (BD-Matter-OtaImages-DeleteProductWithoutMode).
	t.Run("refuses a pattern without a vendor and narrows by product without a mode", func(t *testing.T) {
		t.Parallel()
		imgs, _, _ := deleteFixture(t)
		if _, err := imgs.Delete(ctx, DeleteOptions{Modes: ModesOf(ModeProd)}); !errors.Is(err, ErrOTA) {
			t.Fatalf("Delete without vendor = %v", err)
		}
		if n, err := imgs.Delete(ctx, DeleteOptions{Products: OneProduct(vendor, product)}); err != nil || n != 1 {
			t.Fatalf("Delete = %d, %v, want 1", n, err)
		}
		remainingIs8001(t, imgs)
	})
}

func TestImagesOpenParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// DclOtaUpdateServiceTest.ts:1309-1338 at 2fc8945be
	t.Run("returns file designator for existing file", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		img := createOtaImage(t, 0xfff1, 0x8000, 3)
		imgs := onlineImages(nil)
		mustDownload(t, imgs, ledgerUpdate(f.add("/ota-v3.bin", img), 0xfff1, 0x8000, 3, len(img), 0), true)
		blob, err := imgs.Open(ctx, "fff1.8000.prod.3")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(io.NewSectionReader(blob, 0, blob.Size()))
		if err != nil || !bytes.Equal(got, img) {
			t.Fatalf("read %d bytes (%v), want the stored image", len(got), err)
		}
	})

	// DclOtaUpdateServiceTest.ts:1340-1346 at 2fc8945be
	t.Run("throws error for non-existent file with invalid pattern", func(t *testing.T) {
		t.Parallel()
		_, err := offlineImages(nil).Open(ctx, "nonexistent")
		if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "invalid OTA filename format") {
			t.Fatalf("Open = %v", err)
		}
	})

	// DclOtaUpdateServiceTest.ts:1348-1352 at 2fc8945be
	t.Run("throws error for non-existent file with valid pattern", func(t *testing.T) {
		t.Parallel()
		_, err := offlineImages(nil).Open(ctx, "0.0.test.1")
		if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "OTA file not found") {
			t.Fatalf("Open = %v", err)
		}
	})
}

func TestImagesSpecificationVersionParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const meta = "fff1.8000.prod.3" + metaSuffix
	vendor, product := datatype.VendorID(0xfff1), uint16(0x8000)
	// storedUpdate (DclOtaUpdateServiceTest.ts:1356-1375 at 2fc8945be): the v3
	// image served by the mock.
	storedUpdate := func(t *testing.T, spec uint32) (UpdateInfo, *fetchMock) {
		t.Helper()
		f := newFetchMock(t)
		img := createOtaImage(t, 0xfff1, 0x8000, 3)
		return ledgerUpdate(f.add("/ota3.bin", img), 0xfff1, 0x8000, 3, len(img), spec), f
	}
	entry := func(t *testing.T, imgs *Images) StoredImage {
		t.Helper()
		found := findAll(t, imgs, FindOptions{Products: OneProduct(vendor, product)})
		if len(found) != 1 {
			t.Fatalf("found %v, want one image", filenames(found))
		}
		return found[0]
	}

	// DclOtaUpdateServiceTest.ts:1377-1395 at 2fc8945be
	t.Run("keeps the specification version of a stored image", func(t *testing.T) {
		t.Parallel()
		info, _ := storedUpdate(t, 0x01040200)
		imgs := onlineImages(nil)
		mustDownload(t, imgs, info, true)
		if got := entry(t, imgs).SpecificationVersion; got != 0x01040200 {
			t.Fatalf("specification version %#x", got)
		}
		u, ok := found(imgs.CheckForUpdate(ctx, 0xfff1, 0x8000, 2, CheckOptions{Stored: StoredModes(), Ledgers: ProductionLedger}))
		if !ok || u.SoftwareVersion != 3 || u.SpecificationVersion != 0x01040200 {
			t.Fatalf("update %+v (%v)", u, ok)
		}
	})

	// DclOtaUpdateServiceTest.ts:1397-1406 at 2fc8945be
	t.Run("drops the specification version when an image is stored again without one", func(t *testing.T) {
		t.Parallel()
		info, _ := storedUpdate(t, 0x01040200)
		imgs := onlineImages(nil)
		mustDownload(t, imgs, info, true)
		without := info
		without.SpecificationVersion = 0
		mustDownload(t, imgs, without, true)
		if got := entry(t, imgs).SpecificationVersion; got != 0 {
			t.Fatalf("specification version %#x, want none", got)
		}
	})

	// DclOtaUpdateServiceTest.ts:1408-1417 at 2fc8945be
	t.Run("records the specification version when an already stored image is reused", func(t *testing.T) {
		t.Parallel()
		info, f := storedUpdate(t, 0)
		imgs := onlineImages(nil)
		mustDownload(t, imgs, info, true)
		with := info
		with.SpecificationVersion = 0x01040200
		mustDownload(t, imgs, with, false)
		if got := entry(t, imgs).SpecificationVersion; got != 0x01040200 {
			t.Fatalf("specification version %#x", got)
		}
		if n := len(f.callLog()); n != 1 {
			t.Fatalf("%d fetches, want the reuse to fetch nothing", n)
		}
	})

	// DclOtaUpdateServiceTest.ts:1419-1426 at 2fc8945be
	t.Run("does not store an invalid specification version", func(t *testing.T) {
		t.Parallel()
		info, _ := storedUpdate(t, 0)
		b := &MemoryBlobs{}
		mustDownload(t, onlineImages(b), info, true)
		if hasBlob(t, b, meta) {
			t.Fatal("a specification version record was stored")
		}
	})

	// DclOtaUpdateServiceTest.ts:1428-1449 at 2fc8945be
	t.Run("removes unreadable metadata when reading it", func(t *testing.T) {
		t.Parallel()
		info, _ := storedUpdate(t, 0x01040200)
		b := &MemoryBlobs{}
		imgs := onlineImages(b)
		mustDownload(t, imgs, info, true)
		if err := b.Put(ctx, meta, []byte("not json")); err != nil {
			t.Fatal(err)
		}
		if got := entry(t, imgs).SpecificationVersion; got != 0 {
			t.Fatalf("specification version %#x, want none", got)
		}
		if hasBlob(t, b, meta) {
			t.Fatal("the unreadable record was kept")
		}
	})

	// The case of DclOtaUpdateServiceTest.ts:1451-1463 at 2fc8945be, with this
	// store's outcome: the image a failed download was to replace stays, and its
	// record with it (BD-Matter-OTAImage-HiddenUntilVerified).
	t.Run("keeps the specification version with the image when a forced download fails", func(t *testing.T) {
		t.Parallel()
		info, f := storedUpdate(t, 0x01040200)
		b := &MemoryBlobs{}
		imgs := onlineImages(b)
		mustDownload(t, imgs, info, true)
		broken := info
		v := info.record
		v.OTAURL = f.url("/broken.bin")
		broken.record = v
		if _, err := imgs.DownloadUpdate(ctx, broken, true); !errors.Is(err, ErrOTA) {
			t.Fatalf("DownloadUpdate of a missing image = %v", err)
		}
		if got := entry(t, imgs).SpecificationVersion; got != 0x01040200 {
			t.Fatalf("specification version %#x beside the stored image", got)
		}
	})

	// DclOtaUpdateServiceTest.ts:1465-1477 at 2fc8945be
	t.Run("removes the specification version with the stored image", func(t *testing.T) {
		t.Parallel()
		info, _ := storedUpdate(t, 0x01040200)
		b := &MemoryBlobs{}
		imgs := onlineImages(b)
		mustDownload(t, imgs, info, true)
		if !hasBlob(t, b, meta) {
			t.Fatal("no specification version record")
		}
		if n, err := imgs.Delete(ctx, DeleteOptions{Filename: "fff1.8000.prod.3"}); err != nil || n != 1 {
			t.Fatalf("Delete = %d, %v", n, err)
		}
		if hasBlob(t, b, meta) {
			t.Fatal("the record outlived the image")
		}
	})

	// DclOtaUpdateServiceTest.ts:1479-1488 at 2fc8945be
	t.Run("removes the specification version when all versions of a mode are deleted", func(t *testing.T) {
		t.Parallel()
		info, _ := storedUpdate(t, 0x01040200)
		b := &MemoryBlobs{}
		imgs := onlineImages(b)
		mustDownload(t, imgs, info, true)
		if n, err := imgs.Delete(ctx, DeleteOptions{Products: OneProduct(vendor, product), Modes: ModesOf(ModeProd)}); err != nil || n != 1 {
			t.Fatalf("Delete = %d, %v", n, err)
		}
		if hasBlob(t, b, meta) {
			t.Fatal("the record outlived the image")
		}
	})

	// DclOtaUpdateServiceTest.ts:1490-1499 at 2fc8945be
	t.Run("removes the specification version when all files of a vendor are deleted", func(t *testing.T) {
		t.Parallel()
		info, _ := storedUpdate(t, 0x01040200)
		b := &MemoryBlobs{}
		imgs := onlineImages(b)
		mustDownload(t, imgs, info, true)
		if n, err := imgs.Delete(ctx, DeleteOptions{Products: VendorProducts(vendor)}); err != nil || n != 1 {
			t.Fatalf("Delete = %d, %v", n, err)
		}
		if hasBlob(t, b, meta) {
			t.Fatal("the record outlived the image")
		}
	})

	// DclOtaUpdateServiceTest.ts:1501-1519 at 2fc8945be
	t.Run("takes the specification version for a local image from the options", func(t *testing.T) {
		t.Parallel()
		img := createOtaImage(t, 0xfff1, 0x8000, 3)
		imgs := onlineImages(nil)
		info, err := UpdateInfoFromImage(bytes.NewReader(img), LocalImageOptions{SpecificationVersion: 0x01060100})
		if err != nil {
			t.Fatal(err)
		}
		if info.Source != dcl.SourceLocal || info.MaxApplicable != 2 || info.MinApplicable != 0 {
			t.Fatalf("update info %+v", info)
		}
		if _, err := imgs.Store(ctx, img, ModeLocal, &info); err != nil {
			t.Fatal(err)
		}
		if got := entry(t, imgs).SpecificationVersion; got != 0x01060100 {
			t.Fatalf("specification version %#x", got)
		}
	})
}

// flakyBlobs is a blob store with one failing image read; reads of the record
// beside the image do not use it up (failNextRead,
// DclOtaUpdateServiceTest.ts:1958-1965 at 2fc8945be).
type flakyBlobs struct {
	MemoryBlobs
	mu   sync.Mutex
	fail error
}

func (f *flakyBlobs) failNextRead(err error) {
	f.mu.Lock()
	f.fail = err
	f.mu.Unlock()
}

func (f *flakyBlobs) Get(ctx context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	err := f.fail
	if err != nil && !strings.HasSuffix(name, metaSuffix) {
		f.fail = nil
	} else {
		err = nil
	}
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.MemoryBlobs.Get(ctx, name)
}

func TestImagesOfflineParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	vendor, product := datatype.VendorID(0xfff1), uint16(0x8000)
	// storedV3Service (DclOtaUpdateServiceTest.ts:1882-1888 at 2fc8945be): v3
	// stored as prod, offline unless asked.
	storedV3 := func(t *testing.T, f *fetchMock, b Blobs, offline bool) (*Images, UpdateInfo) {
		t.Helper()
		img := createOtaImage(t, 0xfff1, 0x8000, 3)
		imgs := onlineImages(b)
		if offline {
			imgs = offlineImages(b)
		}
		info := ledgerUpdate(f.url("/ota-v3.bin"), 0xfff1, 0x8000, 3, 0, 0)
		if _, err := imgs.Store(ctx, img, ModeProd, &info); err != nil {
			t.Fatal(err)
		}
		return imgs, info
	}
	storedNames := func(imgs *Images) []string {
		return filenames(findAll(t, imgs, FindOptions{Products: OneProduct(vendor, product)}))
	}
	badChecksum := func(info UpdateInfo) UpdateInfo {
		v := info.record
		v.OTAChecksum, v.OTAChecksumType = "x", 99
		info.record = v
		return info
	}

	// DclOtaUpdateServiceTest.ts:1890-1910 at 2fc8945be
	t.Run("asks the DCL nothing and finds only stored updates", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		imgs, _ := storedV3(t, f, nil, true)
		u, ok := found(imgs.CheckForUpdate(ctx, 0xfff1, 0x8000, 2, CheckOptions{Stored: StoredModes(ModeTest, ModeLocal)}))
		if !ok || u.SoftwareVersion != 3 || u.Source != dcl.SourceProduction {
			t.Fatalf("stored update %+v (%v)", u, ok)
		}
		if u, ok := found(imgs.CheckForUpdate(ctx, 0xfff1, 0x8000, 2, CheckOptions{})); ok {
			t.Fatalf("found %+v without the stored images", u)
		}
		if got := f.callLog(); len(got) != 0 {
			t.Fatalf("call log %v", got)
		}
	})

	// DclOtaUpdateServiceTest.ts:1912-1922 at 2fc8945be
	t.Run("serves a stored image and downloads none it lacks", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		f.add("/ota-v4.bin", createOtaImage(t, 0xfff1, 0x8000, 4))
		imgs, info := storedV3(t, f, nil, true)
		if name := mustDownload(t, imgs, info, false); name != "fff1.8000.prod.3" {
			t.Fatalf("designator %q", name)
		}
		v4 := ledgerUpdate(f.url("/ota-v4.bin"), 0xfff1, 0x8000, 4, 0, 0)
		if _, err := imgs.DownloadUpdate(ctx, v4, false); !errors.Is(err, ErrOTA) || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("DownloadUpdate of v4 = %v", err)
		}
		if got := f.callLog(); len(got) != 0 {
			t.Fatalf("call log %v", got)
		}
	})

	// DclOtaUpdateServiceTest.ts:1924-1936 at 2fc8945be
	t.Run("keeps a stored image when a forced download is refused", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		imgs, info := storedV3(t, f, nil, true)
		if _, err := imgs.DownloadUpdate(ctx, info, true); !errors.Is(err, ErrOTA) || !strings.Contains(err.Error(), "the stored one stays") {
			t.Fatalf("forced DownloadUpdate = %v", err)
		}
		if got := storedNames(imgs); !slices.Equal(got, []string{"fff1.8000.prod.3"}) {
			t.Fatalf("stored %v", got)
		}
		if got := f.callLog(); len(got) != 0 {
			t.Fatalf("call log %v", got)
		}
	})

	// DclOtaUpdateServiceTest.ts:1938-1951 at 2fc8945be
	t.Run("removes a stored image that fails validation and downloads none", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		imgs, info := storedV3(t, f, nil, true)
		_, err := imgs.DownloadUpdate(ctx, badChecksum(info), false)
		want := "offline, and the store has no valid image fff1.8000.prod.3 (v3.0.0)"
		if !errors.Is(err, ErrOTA) || !strings.Contains(err.Error(), want) {
			t.Fatalf("DownloadUpdate = %v", err)
		}
		if got := storedNames(imgs); len(got) != 0 {
			t.Fatalf("stored %v", got)
		}
		if got := f.callLog(); len(got) != 0 {
			t.Fatalf("call log %v", got)
		}
	})

	// DclOtaUpdateServiceTest.ts:1953-2019 at 2fc8945be, once per kind of read
	// error.
	for _, kind := range []struct {
		name string
		err  error
	}{
		{"storage error", errors.New("read failed")},
		{"I/O error", io.ErrUnexpectedEOF},
	} {
		// DclOtaUpdateServiceTest.ts:1967-1987 at 2fc8945be
		t.Run("keeps a stored image it cannot read ("+kind.name+")", func(t *testing.T) {
			t.Parallel()
			f := newFetchMock(t)
			b := &flakyBlobs{}
			imgs, info := storedV3(t, f, b, true)
			b.failNextRead(kind.err)
			_, err := imgs.DownloadUpdate(ctx, info, false)
			want := "offline, and stored image fff1.8000.prod.3 (v3.0.0) is unreadable, it stays stored"
			if !errors.Is(err, ErrOTA) || !errors.Is(err, kind.err) || !strings.Contains(err.Error(), want) {
				t.Fatalf("DownloadUpdate = %v", err)
			}
			if got := storedNames(imgs); !slices.Equal(got, []string{"fff1.8000.prod.3"}) {
				t.Fatalf("stored %v", got)
			}
			if got := f.callLog(); len(got) != 0 {
				t.Fatalf("call log %v", got)
			}
		})

		// DclOtaUpdateServiceTest.ts:1989-2003 at 2fc8945be
		t.Run("online, replaces a stored image it cannot read ("+kind.name+")", func(t *testing.T) {
			t.Parallel()
			f := newFetchMock(t)
			f.add("/ota-v3.bin", createOtaImage(t, 0xfff1, 0x8000, 3))
			b := &flakyBlobs{}
			imgs, info := storedV3(t, f, b, false)
			b.failNextRead(kind.err)
			if name := mustDownload(t, imgs, info, false); name != "fff1.8000.prod.3" {
				t.Fatalf("designator %q", name)
			}
			if got := f.callLog(); !slices.Equal(got, []string{"/ota-v3.bin"}) {
				t.Fatalf("call log %v", got)
			}
		})

		// DclOtaUpdateServiceTest.ts:2005-2018 at 2fc8945be
		t.Run("online, removes a stored image it cannot read even when no replacement arrives ("+kind.name+")", func(t *testing.T) {
			t.Parallel()
			f := newFetchMock(t)
			b := &flakyBlobs{}
			imgs, info := storedV3(t, f, b, false)
			b.failNextRead(kind.err)
			if _, err := imgs.DownloadUpdate(ctx, info, false); !errors.Is(err, ErrOTA) {
				t.Fatalf("DownloadUpdate = %v", err)
			}
			if got := storedNames(imgs); len(got) != 0 {
				t.Fatalf("stored %v", got)
			}
		})
	}

	// DclOtaUpdateServiceTest.ts:2021-2036 at 2fc8945be
	t.Run("keeps a stored image that fails validation when forced", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		imgs, info := storedV3(t, f, nil, true)
		if _, err := imgs.DownloadUpdate(ctx, badChecksum(info), true); !errors.Is(err, ErrOTA) || !strings.Contains(err.Error(), "the stored one stays") {
			t.Fatalf("DownloadUpdate = %v", err)
		}
		if got := storedNames(imgs); !slices.Equal(got, []string{"fff1.8000.prod.3"}) {
			t.Fatalf("stored %v", got)
		}
		if got := f.callLog(); len(got) != 0 {
			t.Fatalf("call log %v", got)
		}
	})

	// DclOtaUpdateServiceTest.ts:2038-2050 at 2fc8945be
	t.Run("reads no image from a URL", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		url := f.add("/ota-v3.bin", createOtaImage(t, 0xfff1, 0x8000, 3))
		if _, err := offlineImages(nil).UpdateInfoFromURL(ctx, url, LocalImageOptions{}); !errors.Is(err, ErrOTA) || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("UpdateInfoFromURL = %v", err)
		}
		if got := f.callLog(); len(got) != 0 {
			t.Fatalf("call log %v", got)
		}
	})

	// createUpdateInfoFromFile online (DclOtaUpdateService.ts:945-1002 at
	// 2fc8945be): the image's header is the update, of the local source, and
	// DownloadUpdate fetches it from the URL into the local mode; another
	// scheme is refused.
	t.Run("reads a local update from a URL online and downloads it", func(t *testing.T) {
		t.Parallel()
		f := newFetchMock(t)
		url := f.add("/ota-v3.bin", createOtaImage(t, 0xfff1, 0x8000, 3))
		imgs := onlineImages(nil)
		if _, err := imgs.UpdateInfoFromURL(ctx, "file:///tmp/ota.bin", LocalImageOptions{}); !errors.Is(err, ErrOTA) {
			t.Fatalf("UpdateInfoFromURL of a file URL = %v", err)
		}
		info, err := imgs.UpdateInfoFromURL(ctx, url, LocalImageOptions{SpecificationVersion: 0x01060100})
		if err != nil {
			t.Fatal(err)
		}
		if info.Source != dcl.SourceLocal || info.SoftwareVersion != 3 || info.MaxApplicable != 2 {
			t.Fatalf("update info %+v", info)
		}
		if name := mustDownload(t, imgs, info, false); name != "fff1.8000.local.3" {
			t.Fatalf("designator %q", name)
		}
		if got := findAll(t, imgs, FindOptions{Modes: ModesOf(ModeLocal)}); len(got) != 1 || got[0].SpecificationVersion != 0x01060100 {
			t.Fatalf("stored %+v", got)
		}
	})
}
