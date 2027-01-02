// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
)

var errDisk = errors.New("disk unreachable")

// brokenBlobs is a store in memory whose read of one file fails from the
// offset from on, 0 being its opening.
type brokenBlobs struct {
	MemoryBlobs
	name string
	from int64
	err  error
}

func (b *brokenBlobs) Get(ctx context.Context, name string) ([]byte, error) {
	if b.err != nil && name == b.name {
		return nil, b.err
	}
	return b.MemoryBlobs.Get(ctx, name)
}

func (b *brokenBlobs) OpenBlob(ctx context.Context, name string) (bdx.Blob, error) {
	data, err := b.MemoryBlobs.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	if b.err == nil || name != b.name {
		return brokenBlob{data: data, from: int64(len(data))}, nil
	}
	if b.from == 0 {
		return nil, b.err
	}
	return brokenBlob{data: data, from: b.from, err: b.err}, nil
}

func (b *brokenBlobs) CreateBlob(context.Context, string) (BlobWriter, error) {
	return nil, errors.ErrUnsupported
}

type brokenBlob struct {
	data []byte
	from int64
	err  error
}

func (b brokenBlob) Size() int64 { return int64(len(b.data)) }

func (b brokenBlob) ReadAt(p []byte, off int64) (int, error) {
	n := copy(p, b.data[min(off, b.from):b.from])
	if n < len(p) {
		return n, b.err
	}
	return n, nil
}

// TestFindSaysWhatItCouldNotRead: Find returns the images it read beside an
// error naming each selected one it could not read, leaves a file out that
// holds no image, and returns no list when the store cannot be listed.
func TestFindSaysWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	const broken = "fff1.8000.prod.4"
	var log bytes.Buffer
	b := &brokenBlobs{}
	imgs := NewImages(ImagesConfig{Blobs: plainBlobs{b}, Logger: slog.New(slog.NewTextHandler(&log, nil))})
	for _, v := range []uint32{3, 4, 5} {
		if _, err := imgs.Store(t.Context(), createOtaImage(t, 0xfff1, 0x8000, v), ModeProd, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Put(t.Context(), "fff1.8000.prod.5", []byte("no image")); err != nil {
		t.Fatal(err)
	}
	b.name, b.err = broken, errDisk
	stored, err := imgs.Find(t.Context(), FindOptions{})
	if got := filenames(stored); !slices.Equal(got, []string{"fff1.8000.prod.3"}) {
		t.Errorf("found %v, want the image of version 3 alone", got)
	}
	var ue *UnreadableImageError
	if !errors.As(err, &ue) || ue.Filename != broken || ue.SoftwareVersion != 4 || !errors.Is(err, errDisk) || !errors.Is(err, ErrOTA) {
		t.Errorf("Find = %v, want %s named with its cause", err, broken)
	}
	for _, line := range []string{"msg=ota.images.unreadable file=" + broken, "msg=ota.images.damaged file=fff1.8000.prod.5"} {
		if !strings.Contains(log.String(), line) {
			t.Errorf("the log lacks %q:\n%s", line, log.String())
		}
	}
	for _, opts := range []FindOptions{{Products: OneProduct(0xfff1, 0x8001)}, {Modes: ModesOf(ModeLocal)}} {
		if stored, err := imgs.Find(t.Context(), opts); len(stored) != 0 || err != nil {
			t.Errorf("Find(%+v) = %v, %v; want nothing: the unread image is not selected", opts, stored, err)
		}
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if stored, err := imgs.Find(ended, FindOptions{}); stored != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("Find with an ended context = %v, %v", stored, err)
	}
}

// TestCheckForUpdateOverAnUnreadImage: an image that could not be read fails a
// check that finds nothing, beside the ledger's own failure when there is one;
// a check for one version only when it is that version's.
func TestCheckForUpdateOverAnUnreadImage(t *testing.T) {
	t.Parallel()
	b := &brokenBlobs{}
	opts := CheckOptions{Stored: StoredModes()}
	imgs := NewImages(ImagesConfig{Blobs: plainBlobs{b}, Logger: quietLog()})
	if _, err := imgs.Store(t.Context(), createOtaImage(t, 0xfff1, 0x8000, 4), ModeProd, nil); err != nil {
		t.Fatal(err)
	}
	b.name, b.err = "fff1.8000.prod.4", errDisk
	if _, err := imgs.CheckForUpdate(t.Context(), 0xfff1, 0x8000, 2, opts); !errors.Is(err, errDisk) || errors.Is(err, dcl.ErrNotFound) {
		t.Errorf("CheckForUpdate = %v, want the failed read and no ErrNotFound", err)
	}
	if _, err := imgs.CheckForVersion(t.Context(), 0xfff1, 0x8000, 2, 4, opts); !errors.Is(err, errDisk) || errors.Is(err, dcl.ErrNotFound) {
		t.Errorf("CheckForVersion of the unread one = %v, want the failed read and no ErrNotFound", err)
	}
	if _, err := imgs.CheckForVersion(t.Context(), 0xfff1, 0x8000, 2, 3, opts); !errors.Is(err, dcl.ErrNotFound) {
		t.Errorf("CheckForVersion of another one = %v, want ErrNotFound", err)
	}
	errLedger := errors.New("ledger unreachable")
	online := NewImages(ImagesConfig{Blobs: plainBlobs{b}, Logger: quietLog(), Ledger: &dcl.OTAVersions{
		Client: &dcl.Client{BaseURL: "https://ledger.invalid", HTTPClient: &http.Client{Transport: failingTransport{errLedger}}},
	}})
	if _, err := online.CheckForUpdate(t.Context(), 0xfff1, 0x8000, 2, opts); !errors.Is(err, errDisk) || !errors.Is(err, errLedger) {
		t.Errorf("CheckForUpdate = %v, want both failures", err)
	}
}

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// TestStoreWhoseReadBackFails: an image that cannot be read back is not
// reported as stored with an empty entry.
func TestStoreWhoseReadBackFails(t *testing.T) {
	t.Parallel()
	b := &brokenBlobs{name: "fff1.8000.prod.3", err: errDisk}
	imgs := NewImages(ImagesConfig{Blobs: plainBlobs{b}, Logger: quietLog()})
	if st, err := imgs.Store(t.Context(), createOtaImage(t, 0xfff1, 0x8000, 3), ModeProd, nil); !errors.Is(err, errDisk) {
		t.Errorf("Store = %+v, %v; want the failed read", st, err)
	}
}

// TestTrimKeepsAnImageOfUnknownOrigin: an image whose provenance record cannot
// be read may be the host's own, so Trim leaves it.
func TestTrimKeepsAnImageOfUnknownOrigin(t *testing.T) {
	t.Parallel()
	b := &brokenBlobs{}
	imgs := NewImages(ImagesConfig{Blobs: plainBlobs{b}, Logger: quietLog(), MaxTotalSize: 1})
	st, err := imgs.Store(t.Context(), createOtaImage(t, 0xfff1, 0x8000, 3), ModeProd, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.name, b.err = st.Filename+originSuffix, errDisk
	removed, err := imgs.Trim(t.Context(), func(datatype.VendorID, uint16) bool { return false })
	if names := listed(t, b); removed != 0 || !slices.Contains(names, st.Filename) {
		t.Fatalf("Trim removed %d, left %v; want the host's image kept", removed, names)
	}
	if !errors.Is(err, errDisk) {
		t.Errorf("Trim = %v, want the failed read", err)
	}
}

// TestOpenTellsAFailedReadFromNoImage: an image whose provenance cannot be read
// is not opened, and the error is the store's, not that of a missing file.
func TestOpenTellsAFailedReadFromNoImage(t *testing.T) {
	t.Parallel()
	b := &brokenBlobs{}
	imgs := NewImages(ImagesConfig{Blobs: plainBlobs{b}, Logger: quietLog()})
	st, err := imgs.Store(t.Context(), createOtaImage(t, 0xfff1, 0x8000, 3), ModeProd, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.name, b.err = st.Filename+originSuffix, errDisk
	if blob, err := imgs.Open(t.Context(), st.Filename); blob != nil || !errors.Is(err, errDisk) || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open = %v, %v; want the failed read alone", blob, err)
	}
	if _, err := imgs.DownloadUpdate(t.Context(), storedUpdate(st), false); !errors.Is(err, errDisk) {
		t.Errorf("DownloadUpdate = %v, want the failed read", err)
	}
}

// TestReadFailingInsideAnImageIsNoVerdict: a read of a stored image that fails
// behind its header says nothing about the image: an offline store keeps it.
func TestReadFailingInsideAnImageIsNoVerdict(t *testing.T) {
	t.Parallel()
	b := &brokenBlobs{}
	imgs := NewImages(ImagesConfig{Blobs: b, Logger: quietLog()})
	img := createOtaImage(t, 0xfff1, 0x8000, 3)
	st, err := imgs.Store(t.Context(), img, ModeProd, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.name, b.from, b.err = st.Filename, int64(len(img)-1), errDisk
	if _, err := imgs.DownloadUpdate(t.Context(), storedUpdate(st), false); !errors.Is(err, errDisk) {
		t.Errorf("DownloadUpdate = %v, want the failed read", err)
	}
	if names := listed(t, b); !slices.Contains(names, st.Filename) {
		t.Errorf("stored %v, want the image kept", names)
	}
}
