// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/bdx"
)

// streamOnlyBlobs is a backend that opts in to [BlobStreamer] on its own
// type and refuses every whole-slice Put or Get of an image, so a download
// that buffers the image fails. A record (.meta) and a provenance record (.origin) are small and still
// go through Put and Get. Its files live in the embedded MemoryBlobs; it counts its writers' Commits and
// Aborts.
type streamOnlyBlobs struct {
	MemoryBlobs
	mu              sync.Mutex
	commits, aborts int
}

var errWholeSlice = errors.New("whole-slice image access")

// record reports whether name is a small record that goes through Put
// and Get: an image's .meta or .origin.
func record(name string) bool {
	return strings.HasSuffix(name, metaSuffix) || strings.HasSuffix(name, originSuffix)
}

func (s *streamOnlyBlobs) Put(ctx context.Context, name string, data []byte) error {
	if !record(name) {
		return errWholeSlice
	}
	return s.MemoryBlobs.Put(ctx, name, data)
}

func (s *streamOnlyBlobs) Get(ctx context.Context, name string) ([]byte, error) {
	if !record(name) {
		return nil, errWholeSlice
	}
	return s.MemoryBlobs.Get(ctx, name)
}

func (s *streamOnlyBlobs) CreateBlob(_ context.Context, name string) (BlobWriter, error) {
	return &countingWriter{s: s, name: name}, nil
}

func (s *streamOnlyBlobs) OpenBlob(ctx context.Context, name string) (bdx.Blob, error) {
	b, err := s.MemoryBlobs.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(b), nil
}

// countingWriter buffers one file and stores it at Commit.
type countingWriter struct {
	s    *streamOnlyBlobs
	name string
	buf  bytes.Buffer
	done bool
}

func (w *countingWriter) Write(p []byte) (int, error) {
	if w.done {
		return 0, errors.New("write after Commit or Abort")
	}
	return w.buf.Write(p)
}

func (w *countingWriter) Commit(context.Context) error {
	if w.done {
		return errors.New("Commit after Commit or Abort")
	}
	w.done = true
	w.s.mu.Lock()
	w.s.commits++
	w.s.mu.Unlock()
	return w.s.MemoryBlobs.Put(context.Background(), w.name, w.buf.Bytes())
}

func (w *countingWriter) Abort(context.Context) error {
	w.s.mu.Lock()
	w.s.aborts++
	w.s.mu.Unlock()
	w.done = true
	return nil
}

func (s *streamOnlyBlobs) counts() (commits, aborts int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commits, s.aborts
}

// plainBlobs is a backend without the streaming side: only [Blobs].
type plainBlobs struct{ Blobs }

func listed(t *testing.T, b Blobs) []string {
	t.Helper()
	names, err := b.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// TestImagesStreamedDownload: through a BlobStreamer the image is written
// as it arrives, checked on the way and served from the backend in
// place — the whole-slice Put and Get are never used; the stored image
// is found, reused and opened as one downloaded through memory is.
func TestImagesStreamedDownload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFetchMock(t)
	img := createOtaImage(t, 0xfff1, 0x8000, 3)
	info := ledgerUpdate(f.add("/ota-v3.bin", img), 0xfff1, 0x8000, 3, len(img), 7)
	b := &streamOnlyBlobs{}
	imgs := onlineImages(b)
	name := mustDownload(t, imgs, info, false)
	if c, a := b.counts(); c != 1 || a != 0 {
		t.Fatalf("%d commits, %d aborts; want 1 and 0", c, a)
	}
	if got := listed(t, b); !slices.Equal(got, []string{name, name + metaSuffix, name + originSuffix}) {
		t.Fatalf("stored %v", got)
	}
	found := findAll(t, imgs, FindOptions{})
	if len(found) != 1 || found[0].Filename != name || found[0].Size != len(img) || found[0].SpecificationVersion != 7 {
		t.Fatalf("Find %+v", found)
	}
	blob, err := imgs.Open(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(io.NewSectionReader(blob, 0, blob.Size()))
	if err != nil || !bytes.Equal(got, img) {
		t.Fatalf("served %d bytes (%v), want the image's %d", len(got), err, len(img))
	}
	// A second download finds the stored image valid, read in place.
	mustDownload(t, imgs, info, false)
	if n := len(f.callLog()); n != 1 {
		t.Fatalf("%d fetches, want the first only", n)
	}
}

// TestImagesStreamedDownloadRefused: a streamed image that fails a check
// leaves no file and no record, and neither does one whose download fails: both
// are aborted, never committed — with the errors of the buffered path.
func TestImagesStreamedDownloadRefused(t *testing.T) {
	t.Parallel()
	img := createOtaImage(t, 0xfff1, 0x8000, 3)
	for _, tc := range []struct {
		name string
		edit func(f *fetchMock, info UpdateInfo) UpdateInfo
		want string
	}{
		{"the ledger's checksum", func(_ *fetchMock, info UpdateInfo) UpdateInfo {
			l := info.record
			l.OTAChecksum, l.OTAChecksumType = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", 1
			info.record = l
			return info
		}, "checksum"},
		{"the ledger's size", func(_ *fetchMock, info UpdateInfo) UpdateInfo {
			l := info.record
			l.OTAFileSize++
			info.record = l
			return info
		}, "bytes"},
		{"the header's version", func(_ *fetchMock, info UpdateInfo) UpdateInfo {
			info.SoftwareVersion, info.record.SoftwareVersion = 4, 4
			return info
		}, "version"},
		{"a failed fetch", func(f *fetchMock, info UpdateInfo) UpdateInfo {
			info.record.OTAURL = f.url("/missing.bin")
			return info
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFetchMock(t)
			info := tc.edit(f, ledgerUpdate(f.add("/ota-v3.bin", img), 0xfff1, 0x8000, 3, len(img), 7))
			for _, backend := range []string{"streamed", "buffered"} {
				b := &streamOnlyBlobs{}
				var blobs Blobs = b
				if backend == "buffered" {
					blobs = plainBlobs{&MemoryBlobs{}}
				}
				_, err := onlineImages(blobs).DownloadUpdate(context.Background(), info, false)
				if !errors.Is(err, ErrOTA) || errors.Is(err, errWholeSlice) || !strings.Contains(strings.ToLower(err.Error()), tc.want) {
					t.Fatalf("%s: DownloadUpdate = %v, want an ErrOTA naming %q", backend, err, tc.want)
				}
				if got := listed(t, blobs); len(got) != 0 {
					t.Fatalf("%s: stored %v after a refused download", backend, got)
				}
				if backend == "streamed" {
					if c, a := b.counts(); c != 0 || a != 1 {
						t.Fatalf("%d commits, %d aborts; want 0 and 1", c, a)
					}
				}
			}
		})
	}
}

// TestImagesStreamedImageHiddenUntilVerified: a streamed image is neither found
// nor opened before all of it arrived and passed its checks.
func TestImagesStreamedImageHiddenUntilVerified(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	img := createOtaImage(t, 0xfff1, 0x8000, 3)
	info := ledgerUpdate("https://example.invalid/ota.bin", 0xfff1, 0x8000, 3, len(img), 0)
	imgs := onlineImages(&streamOnlyBlobs{})
	imgs.fetch = func(_ context.Context, _ UpdateInfo, w io.Writer) error {
		_, err := w.Write(img)
		if found := findAll(t, imgs, FindOptions{}); len(found) != 0 {
			t.Errorf("Find before the download ended: %+v", found)
		}
		if _, err := imgs.Open(ctx, info.imageName().String()); err == nil {
			t.Error("Open before the download ended served the image")
		}
		return err
	}
	name := mustDownload(t, imgs, info, false)
	if found := findAll(t, imgs, FindOptions{}); len(found) != 1 || found[0].Filename != name {
		t.Fatalf("Find after the download: %+v", found)
	}
}

// TestMemoryBlobsDoesNotStream: MemoryBlobs, and a type that embeds it
// to override Get and Put, keep the buffered path — the capability is
// opt-in on a backend's own type.
func TestMemoryBlobsDoesNotStream(t *testing.T) {
	t.Parallel()
	for _, b := range []Blobs{&MemoryBlobs{}, &flakyBlobs{}} {
		if _, ok := b.(BlobStreamer); ok {
			t.Fatalf("%T is a BlobStreamer", b)
		}
	}
}

// TestImagesBufferedDownloadWithoutStreamer: a backend without the
// streaming side keeps the buffered path — Put and Get.
func TestImagesBufferedDownloadWithoutStreamer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFetchMock(t)
	img := createOtaImage(t, 0xfff1, 0x8000, 3)
	info := ledgerUpdate(f.add("/ota-v3.bin", img), 0xfff1, 0x8000, 3, len(img), 0)
	mem := &MemoryBlobs{}
	imgs := onlineImages(plainBlobs{mem})
	name := mustDownload(t, imgs, info, false)
	if b, err := mem.Get(ctx, name); err != nil || !bytes.Equal(b, img) {
		t.Fatalf("stored %d bytes (%v)", len(b), err)
	}
	blob, err := imgs.Open(ctx, name)
	if err != nil || blob.Size() != int64(len(img)) {
		t.Fatalf("Open = %v, %v", blob, err)
	}
}

// TestImagesStreamedDownloadUnderTheChecksumRule: under the default
// configuration — a ledger image needs the ledger's checksum — a streamed
// download of a record with its checksum records the image's provenance
// (.origin, through Put like .meta), so the stored image opens and is
// offered from the store afterwards, as one downloaded through memory is.
func TestImagesStreamedDownloadUnderTheChecksumRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFetchMock(t)
	img := createOtaImage(t, 0xfff1, 0x8000, 3)
	info := withChecksum(ledgerUpdate(f.add("/ota-v3.bin", img), 0xfff1, 0x8000, 3, len(img), 7), img)
	b := &streamOnlyBlobs{}
	imgs := NewImages(ImagesConfig{Blobs: b, Ledger: hostLedger(0), Logger: quietLog()})
	name := mustDownload(t, imgs, info, false)
	if c, a := b.counts(); c != 1 || a != 0 {
		t.Fatalf("%d commits, %d aborts; want 1 and 0", c, a)
	}
	if got := listed(t, b); !slices.Equal(got, []string{name, name + metaSuffix, name + originSuffix}) {
		t.Fatalf("stored %v; want the image, its record and its provenance", got)
	}
	blob, err := imgs.Open(ctx, name)
	if err != nil {
		t.Fatalf("Open of the streamed image: %v", err)
	}
	got, err := io.ReadAll(io.NewSectionReader(blob, 0, blob.Size()))
	if err != nil || !bytes.Equal(got, img) {
		t.Fatalf("served %d bytes (%v), want the image's %d", len(got), err, len(img))
	}
	if u, ok := found(imgs.CheckForUpdate(ctx, 0xfff1, 0x8000, 2, CheckOptions{Stored: StoredModes(ModeTest, ModeLocal)})); !ok || u.SoftwareVersion != 3 {
		t.Fatalf("CheckForUpdate with IncludeStored = %+v, %v; want the stored image offered", u, ok)
	}
}

// TestForcedDownloadKeepsTheImageUntilTheNewOneIsThere: a forced download that
// fails, or whose image is refused, leaves the stored image with its records; it
// is offered and served as before, during the download too.
func TestForcedDownloadKeepsTheImageUntilTheNewOneIsThere(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	img := createOtaImage(t, 0xfff1, 0x8000, 3)
	info := withChecksum(ledgerUpdate("https://example.invalid/ota.bin", 0xfff1, 0x8000, 3, len(img), 7), img)
	for bname, backend := range map[string]func() Blobs{
		"streamed": func() Blobs { return &streamOnlyBlobs{} },
		"buffered": func() Blobs { return &MemoryBlobs{} },
	} {
		for fname, fetch := range map[string]func(w io.Writer) error{
			"no answer":    func(io.Writer) error { return errors.New("no route") },
			"cut short":    func(w io.Writer) error { _, _ = w.Write(img[:40]); return errors.New("reset") },
			"other bytes":  func(w io.Writer) error { _, err := w.Write(make([]byte, len(img))); return err },
			"a byte short": func(w io.Writer) error { _, err := w.Write(img[:len(img)-1]); return err },
		} {
			t.Run(bname+"/"+fname, func(t *testing.T) {
				t.Parallel()
				b := backend()
				imgs := NewImages(ImagesConfig{Blobs: b, Ledger: hostLedger(0), Logger: quietLog()})
				imgs.fetch = func(_ context.Context, _ UpdateInfo, w io.Writer) error { _, err := w.Write(img); return err }
				name := mustDownload(t, imgs, info, false)
				served := func(when string) {
					blob, err := imgs.Open(ctx, name)
					if err != nil {
						t.Errorf("%s: %v", when, err)
						return
					}
					if got, err := io.ReadAll(newBlobReader(blob)); err != nil || !bytes.Equal(got, img) {
						t.Errorf("%s: served %d bytes (%v), want the image", when, len(got), err)
					}
				}
				imgs.fetch = func(_ context.Context, _ UpdateInfo, w io.Writer) error {
					served("during the download")
					return fetch(w)
				}
				if _, err := imgs.DownloadUpdate(ctx, info, true); !errors.Is(err, ErrOTA) {
					t.Fatalf("DownloadUpdate = %v, want ErrOTA", err)
				}
				served("after the failure")
				if got := listed(t, b); !slices.Equal(got, []string{name, name + metaSuffix, name + originSuffix}) {
					t.Errorf("stored %v, want the image and its records", got)
				}
			})
		}
	}
}
