// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package softwareupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"io"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/bdx/otaimage"
)

// storeFromCases are the images StoreFrom and Store must treat alike: a
// valid one, a bad header, one of another vendor and product than info
// names, a truncated one and a corrupted payload.
func storeFromCases(t *testing.T) []struct {
	name  string
	image []byte
	info  *UpdateInfo
} {
	t.Helper()
	good := createOtaImage(t, 0xfff1, 0x8000, 3)
	corrupt := bytes.Clone(good)
	corrupt[len(corrupt)-1] ^= 0xFF
	return []struct {
		name  string
		image []byte
		info  *UpdateInfo
	}{
		{"valid", good, nil},
		{"valid with info", good, &UpdateInfo{VendorID: 0xfff1, ProductID: 0x8000, SoftwareVersion: 3, SpecificationVersion: 7}},
		{"bad header", []byte("not an OTA image at all, not even close"), nil},
		{"wrong vendor and product", good, &UpdateInfo{VendorID: 0xfff2, ProductID: 0x8001, SoftwareVersion: 3}},
		{"truncated", good[:len(good)-100], nil},
		{"corrupted payload", corrupt, nil},
	}
}

// TestImagesStoreFromAsStore (#707): StoreFrom gives the record and the
// error Store gives for the same bytes, on a streaming backend and on one
// without the streaming side; a refused image leaves no file, and on the
// streaming backend it is aborted, never committed.
func TestImagesStoreFromAsStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range storeFromCases(t) {
		for _, backend := range []string{"streamed", "buffered"} {
			t.Run(tc.name+"/"+backend, func(t *testing.T) {
				t.Parallel()
				ref := NewImages(ImagesConfig{Logger: quietLog()})
				want, wantErr := ref.Store(ctx, tc.image, ModeLocal, tc.info)

				vb := &volumeBlobs{}
				var blobs Blobs = vb
				if backend == "buffered" {
					blobs = plainBlobs{&MemoryBlobs{}}
				}
				imgs := NewImages(ImagesConfig{Blobs: blobs, Logger: quietLog()})
				got, err := imgs.StoreFrom(ctx, bytes.NewReader(tc.image), ModeLocal, tc.info)
				if (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
					t.Fatalf("StoreFrom error %v, Store error %v", err, wantErr)
				}
				if err != nil && !errors.Is(err, ErrOTA) {
					t.Fatalf("StoreFrom error %v does not wrap ErrOTA", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("StoreFrom record %+v, Store record %+v", got, want)
				}
				if !slices.Equal(listed(t, blobs), listed(t, ref.blobs)) {
					t.Fatalf("StoreFrom left %v, Store %v", listed(t, blobs), listed(t, ref.blobs))
				}
				if wantErr == nil {
					return
				}
				if names := listed(t, blobs); len(names) != 0 {
					t.Fatalf("a refused image left %v", names)
				}
				if backend == "streamed" {
					if _, commits, aborts, _ := vb.totals(); commits != 0 || aborts > 1 {
						t.Fatalf("%d commits, %d aborts for a refused image; want none committed", commits, aborts)
					}
				}
			})
		}
	}
}

// TestImagesStoreFromRefusedKeepsTheStoredImage (#707): a refused image of
// a name already stored leaves the stored image, its records included, as
// it was.
func TestImagesStoreFromRefusedKeepsTheStoredImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	good := createOtaImage(t, 0xfff1, 0x8000, 3)
	corrupt := bytes.Clone(good)
	corrupt[len(corrupt)-1] ^= 0xFF
	vb := &volumeBlobs{}
	imgs := NewImages(ImagesConfig{Blobs: vb, Logger: quietLog()})
	info := &UpdateInfo{VendorID: 0xfff1, ProductID: 0x8000, SoftwareVersion: 3, SpecificationVersion: 7}
	before, err := imgs.StoreFrom(ctx, bytes.NewReader(good), ModeLocal, info)
	if err != nil {
		t.Fatal(err)
	}
	files := listed(t, vb)
	if _, err := imgs.StoreFrom(ctx, bytes.NewReader(corrupt), ModeLocal, nil); !errors.Is(err, ErrOTA) {
		t.Fatalf("StoreFrom of a corrupted image: %v, want ErrOTA", err)
	}
	if got := listed(t, vb); !slices.Equal(got, files) {
		t.Fatalf("files %v after the refusal, want %v", got, files)
	}
	stored, err := vb.Get(ctx, before.Filename)
	if err != nil || !bytes.Equal(stored, good) {
		t.Fatalf("the stored image changed (err %v)", err)
	}
	if after, ok := imgs.entry(ctx, before.Filename); !ok || !reflect.DeepEqual(after, before) {
		t.Fatalf("record %+v after the refusal, want %+v", after, before)
	}
}

// headBlobs is a streaming backend that keeps of each image file only its
// first KiB — enough for the header the store reads back — and the size
// and SHA-256 of what was written, so a large image costs no memory here.
type headBlobs struct {
	MemoryBlobs
	mu      sync.Mutex
	written map[string]int64
	sums    map[string][]byte
}

func (h *headBlobs) CreateBlob(_ context.Context, name string) (BlobWriter, error) {
	return &headWriter{h: h, name: name, sum: sha256.New()}, nil
}

func (h *headBlobs) OpenBlob(ctx context.Context, name string) (bdx.Blob, error) {
	b, err := h.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(b), nil
}

type headWriter struct {
	h    *headBlobs
	name string
	head []byte
	n    int64
	sum  hash.Hash
}

func (w *headWriter) Write(p []byte) (int, error) {
	if room := 1024 - len(w.head); room > 0 {
		w.head = append(w.head, p[:min(room, len(p))]...)
	}
	w.n += int64(len(p))
	w.sum.Write(p)
	return len(p), nil
}

func (w *headWriter) Commit() error {
	w.h.mu.Lock()
	if w.h.written == nil {
		w.h.written, w.h.sums = map[string]int64{}, map[string][]byte{}
	}
	w.h.written[w.name], w.h.sums[w.name] = w.n, w.sum.Sum(nil)
	w.h.mu.Unlock()
	return w.h.Put(context.Background(), w.name, w.head)
}

func (w *headWriter) Abort() error { return nil }

// patternReader yields 0xA5 bytes without end.
type patternReader struct{}

func (patternReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0xA5
	}
	return len(p), nil
}

// streamedImage is a valid OTA image of vid/pid/version with a payload of
// size bytes, produced as it is read: its bytes are never in memory whole.
// It returns the image's reader, its length and its SHA-256.
func streamedImage(t *testing.T, vid, pid uint16, version uint32, size int64) (r io.Reader, total int64, sum []byte) {
	t.Helper()
	digest := sha256.New()
	if _, err := io.CopyN(digest, patternReader{}, size); err != nil {
		t.Fatal(err)
	}
	hdr, err := otaimage.Header{
		VendorID: vid, ProductID: pid, SoftwareVersion: version, SoftwareVersionString: "v-large",
		PayloadSize: uint64(size), ImageDigestType: otaimage.DigestSHA256, ImageDigest: digest.Sum(nil), //nolint:gosec // size is positive
	}.EncodeTLV()
	if err != nil {
		t.Fatal(err)
	}
	head := make([]byte, 16, 16+len(hdr))
	binary.LittleEndian.PutUint32(head[0:4], otaimage.FileIdentifier)
	total = int64(len(head)+len(hdr)) + size
	binary.LittleEndian.PutUint64(head[4:12], uint64(total))     //nolint:gosec // positive
	binary.LittleEndian.PutUint32(head[12:16], uint32(len(hdr))) //nolint:gosec // at most MaxHeaderSize
	head = append(head, hdr...)
	whole := sha256.New()
	whole.Write(head)
	if _, err := io.CopyN(whole, patternReader{}, size); err != nil {
		t.Fatal(err)
	}
	return io.MultiReader(bytes.NewReader(head), io.LimitReader(patternReader{}, size)), total, whole.Sum(nil)
}

// TestImagesStoreFromLargeImageBoundedHeap (#707): a 200 MiB image is
// stored through a streaming backend with the heap rising by a small
// fraction of the image, every byte written and none held.
func TestImagesStoreFromLargeImageBoundedHeap(t *testing.T) {
	const size = 200 << 20
	r, total, sum := streamedImage(t, 0xfff1, 0x8000, 9, size)
	hb := &headBlobs{}
	imgs := NewImages(ImagesConfig{Blobs: hb, Logger: quietLog()})
	var st StoredImage
	var err error
	alloc, peak := allocDuring(func() { st, err = imgs.StoreFrom(context.Background(), r, ModeLocal, nil) })
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("stored %d bytes; the process allocated %d bytes during the call, heap objects rose by up to %d", total, alloc, peak)
	hb.mu.Lock()
	written, got := hb.written[st.Filename], hb.sums[st.Filename]
	hb.mu.Unlock()
	if written != total || !bytes.Equal(got, sum) {
		t.Fatalf("%s: %d bytes written, want %d, the image's own", st.Filename, written, total)
	}
	// The heap bound is a sixteenth of the image: the copy buffers are
	// KiB-sized, so a buffered image would rise by the image's size.
	if peak > size/16 {
		t.Fatalf("heap objects rose by %d bytes storing a %d-byte image, want at most %d", peak, total, size/16)
	}
}
