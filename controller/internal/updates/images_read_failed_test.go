// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

var errDisk = errors.New("disk unreachable")

// failingBlobs is a store in memory whose list, or whose read of the files
// named, fails; like a store over a network it honours the context.
type failingBlobs struct {
	softwareupdate.MemoryBlobs
	mu   sync.Mutex
	list error
	get  map[string]error
}

func (b *failingBlobs) fail(list error, get map[string]error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.list, b.get = list, get
}

func (b *failingBlobs) List(ctx context.Context) ([]string, error) {
	b.mu.Lock()
	err := b.list
	b.mu.Unlock()
	if err := errors.Join(err, ctx.Err()); err != nil {
		return nil, err
	}
	return b.MemoryBlobs.List(ctx)
}

func (b *failingBlobs) Get(ctx context.Context, name string) ([]byte, error) {
	b.mu.Lock()
	err := b.get[name]
	b.mu.Unlock()
	if err := errors.Join(err, ctx.Err()); err != nil {
		return nil, err
	}
	return b.MemoryBlobs.Get(ctx, name)
}

const (
	image2 = "fff1.8001.prod.2"
	image3 = "fff1.8001.prod.3"
)

// readRig is a manager over an offline store of blobs that holds the test
// product's image of each version, with testPeer's node at version 0.
func readRig(t *testing.T, blobs softwareupdate.Blobs, versions ...uint32) (*managerRig, *kindLog) {
	t.Helper()
	images := softwareupdate.NewImages(softwareupdate.ImagesConfig{Blobs: blobs, Logger: quietLog()})
	for _, v := range versions {
		if _, err := images.Store(t.Context(), createOtaImage(t, 0xFFF1, 0x8001, v), softwareupdate.ModeProd, nil); err != nil {
			t.Fatal(err)
		}
	}
	r := newManagerRig(t, func(c *Config) { c.Images = images })
	r.m.seams().nodes = []prepared{productNode(testPeer, 0x8001)}
	l := &kindLog{}
	r.m.tap(l.add)
	return r, l
}

// wantKnown fails unless the one update the manager lists is testPeer's to
// version; 0 is none.
func wantKnown(t *testing.T, r *managerRig, version uint32) {
	t.Helper()
	got := r.m.AvailableUpdates()
	if version == 0 && len(got) == 0 {
		return
	}
	if len(got) != 1 || got[0].Peer != testPeer || got[0].Info.SoftwareVersion != version {
		t.Fatalf("AvailableUpdates = %+v, want testPeer's update to %d alone (0: none)", got, version)
	}
}

// TestFailedReadOfTheStoredImagesKeepsTheKnownUpdate: a check of an offline
// store that could not read the stored images is a failed check: the update
// known stays, and the error and the event name the product.
func TestFailedReadOfTheStoredImagesKeepsTheKnownUpdate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		blobs  func() (softwareupdate.Blobs, func())
		cancel bool
		stored bool
		want   error
	}{
		"the list fails": {stored: true, want: errDisk, blobs: func() (softwareupdate.Blobs, func()) {
			b := &failingBlobs{}
			return b, func() { b.fail(errDisk, nil) }
		}},
		"the image cannot be read": {stored: true, want: errDisk, blobs: func() (softwareupdate.Blobs, func()) {
			b := &failingBlobs{}
			return b, func() { b.fail(nil, map[string]error{image2: errDisk}) }
		}},
		"its provenance cannot be read": {stored: true, want: errDisk, blobs: func() (softwareupdate.Blobs, func()) {
			b := &failingBlobs{}
			return b, func() { b.fail(nil, map[string]error{image2 + ".origin": errDisk}) }
		}},
		"a context that ended": {stored: true, cancel: true, want: context.Canceled, blobs: func() (softwareupdate.Blobs, func()) {
			return &failingBlobs{}, func() {}
		}},
		"a context that ended, and a store that does not look at it": {stored: true, cancel: true, want: context.Canceled, blobs: func() (softwareupdate.Blobs, func()) {
			b := &softwareupdate.MemoryBlobs{}
			return b, func() { _ = b.Delete(context.Background(), image2) }
		}},
		"a context that ended, in a check of the ledgers only": {cancel: true, want: context.Canceled, blobs: func() (softwareupdate.Blobs, func()) {
			return &softwareupdate.MemoryBlobs{}, func() {}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			blobs, breakIt := tc.blobs()
			r, l := readRig(t, blobs, 2)
			check(t, r.m, 0)
			wantKnown(t, r, 2)
			if !tc.stored { // as a check of the ledgers had found it
				r.m.mu.Lock()
				u := r.m.known[testPeer]
				u.LedgerOnly = true
				r.m.known[testPeer] = u
				r.m.mu.Unlock()
			}
			breakIt()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			got, err := r.m.QueryUpdates(ctx, nil, tc.stored)
			wantKnown(t, r, 2)
			pes := softwareupdate.ProductCheckErrors(err)
			if len(got) != 0 || len(pes) != 1 || pes[0].VendorID != 0xFFF1 || pes[0].ProductID != 0x8001 || !errors.Is(err, tc.want) {
				t.Fatalf("QueryUpdates = %v, %v; want the failure of fff1-8001 by %v", got, err, tc.want)
			}
			if u := r.m.AvailableUpdates()[0]; u.CheckFailedAt.IsZero() || u.CheckError == "" {
				t.Errorf("the update does not show the failed check: %+v", u)
			}
			ev := l.await(t, softwareupdate.UpdateCheckFinished, 1)[0]
			if pes := softwareupdate.ProductCheckErrors(ev.Err); len(pes) != 1 || pes[0].ProductID != 0x8001 {
				t.Errorf("UpdateCheckFinished.Err = %v, want the product named", ev.Err)
			}
			if n := len(l.of(softwareupdate.UpdateWithdrawn)); n != 0 {
				t.Errorf("%d updates withdrawn, want none", n)
			}
		})
	}
}

// TestCompletedReadOfTheStoredImagesWithdraws: a check that read the store and
// found nothing withdraws the update, also when what it read is a file that
// holds no OTA image, or when what it could not read is no update for the node.
func TestCompletedReadOfTheStoredImagesWithdraws(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, b *failingBlobs){
		"the image is gone": func(t *testing.T, b *failingBlobs) {
			t.Helper()
			if err := b.Delete(t.Context(), image2); err != nil {
				t.Fatal(err)
			}
		},
		"the image is damaged": func(t *testing.T, b *failingBlobs) {
			t.Helper()
			if err := b.Put(t.Context(), image2, []byte("no image")); err != nil {
				t.Fatal(err)
			}
		},
		"another product's image cannot be read": func(t *testing.T, b *failingBlobs) {
			t.Helper()
			other := "fff1.8002.prod.9"
			if err := errors.Join(b.Delete(t.Context(), image2), b.Put(t.Context(), other, nil)); err != nil {
				t.Fatal(err)
			}
			b.fail(nil, map[string]error{other: errDisk})
		},
		"an image of the node's own version cannot be read": func(t *testing.T, b *failingBlobs) {
			t.Helper()
			own := "fff1.8001.prod.0"
			if err := errors.Join(b.Delete(t.Context(), image2), b.Put(t.Context(), own, nil)); err != nil {
				t.Fatal(err)
			}
			b.fail(nil, map[string]error{own: errDisk})
		},
		"a local image, which is not admitted, cannot be read": func(t *testing.T, b *failingBlobs) {
			t.Helper()
			local := "fff1.8001.local.9"
			if err := errors.Join(b.Delete(t.Context(), image2), b.Put(t.Context(), local, nil)); err != nil {
				t.Fatal(err)
			}
			b.fail(nil, map[string]error{local: errDisk})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := &failingBlobs{}
			r, l := readRig(t, b, 2)
			check(t, r.m, 0)
			wantKnown(t, r, 2)
			change(t, b)
			if got, err := r.m.QueryUpdates(t.Context(), nil, true); len(got) != 0 || err != nil {
				t.Fatalf("QueryUpdates = %v, %v; want a check that completed and found nothing", got, err)
			}
			wantKnown(t, r, 0)
			l.await(t, softwareupdate.UpdateWithdrawn, 1)
		})
	}
}

// TestUnreadableImageBesideAnotherOne: an image that cannot be read does not
// keep the nodes from the one that can: the check finds that one and succeeds.
func TestUnreadableImageBesideAnotherOne(t *testing.T) {
	t.Parallel()
	b := &failingBlobs{}
	r, _ := readRig(t, b, 2, 3)
	b.fail(nil, map[string]error{image3: errDisk})
	if got, err := r.m.QueryUpdates(t.Context(), nil, true); err != nil || len(got) != 1 || got[0].Info.SoftwareVersion != 2 {
		t.Fatalf("QueryUpdates = %v, %v; want the update to 2", got, err)
	}
	wantKnown(t, r, 2)
	b.fail(nil, nil)
	if got, err := r.m.QueryUpdates(t.Context(), nil, true); err != nil || len(got) != 1 || got[0].Info.SoftwareVersion != 3 {
		t.Fatalf("QueryUpdates = %v, %v; want the update to 3 once its image is read", got, err)
	}
}

// TestQueryImageTellsAFailedReadFromNoImage: a node's QueryImage that meets
// stored images that could not be read fails, and the update queued for the
// node waits on; one that finds nothing for certain, a damaged image or one of
// another version than the consent's included, is answered without an image
// and fails the queued update.
func TestQueryImageTellsAFailedReadFromNoImage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(b *failingBlobs)
		err    error
		offer  uint32
		state  string
	}{
		"the list fails":                {func(b *failingBlobs) { b.fail(errDisk, nil) }, errDisk, 0, "announced"},
		"the consented image is unread": {func(b *failingBlobs) { b.fail(nil, map[string]error{image3: errDisk}) }, errDisk, 0, "announced"},
		"its provenance is unread":      {func(b *failingBlobs) { b.fail(nil, map[string]error{image3 + ".origin": errDisk}) }, errDisk, 0, "announced"},
		"another image is unread":       {func(b *failingBlobs) { b.fail(nil, map[string]error{image2: errDisk}) }, nil, 3, "announced"},
		"gone, and another one is unread": {func(b *failingBlobs) {
			_ = b.Delete(context.Background(), image3)
			b.fail(nil, map[string]error{image2: errDisk})
		}, nil, 0, "failed"},
		"the consented image is damaged":   {func(b *failingBlobs) { _ = b.Put(context.Background(), image3, []byte("no image")) }, nil, 0, "failed"},
		"nothing fails and the image goes": {func(*failingBlobs) {}, nil, 3, "announced"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := &failingBlobs{}
			r, _ := readRig(t, b, 2, 3)
			al := r.interceptAnnouncements(answered)
			r.consentTo(t, 3)
			r.settle(t, al)
			wantPhases(t, r, phase{3, "announced", ""})
			tc.change(b)
			img, ok, err := providerPorts{r.m}.QueryImage(t.Context(), testOTAPeer, provdef.QueryImageRequest{VendorId: 0xFFF1, ProductId: 0x8001})
			if !errors.Is(err, tc.err) || ok != (tc.offer != 0) || img.SoftwareVersion != tc.offer {
				t.Fatalf("QueryImage = %+v, %v, %v; want version %d, %v", img, ok, err, tc.offer, tc.err)
			}
			if err != nil && tc.err != nil && strings.Contains(name, "unread") && !strings.Contains(err.Error(), image3) {
				t.Errorf("%v does not name the image", err)
			}
			r.settle(t, al)
			wantPhases(t, r, phase{3, tc.state, ""})
		})
	}
}

// TestDelegatedQueryImageOfAnUnreadStore: a node that may ask its user itself
// is told of the failure when the only image cannot be read, and is offered
// the one that can.
func TestDelegatedQueryImageOfAnUnreadStore(t *testing.T) {
	t.Parallel()
	b := &failingBlobs{}
	r, _ := readRig(t, b, 2, 3)
	r.m.cfg.DelegateConsentToRequestor = true
	yes := true
	req := provdef.QueryImageRequest{VendorId: 0xFFF1, ProductId: 0x8001, RequestorCanConsent: &yes}
	b.fail(nil, map[string]error{image3: errDisk})
	if img, ok, err := (providerPorts{r.m}).QueryImage(t.Context(), testOTAPeer, req); err != nil || !ok || img.SoftwareVersion != 2 {
		t.Fatalf("QueryImage = %+v, %v, %v; want version 2 offered", img, ok, err)
	}
	b.fail(nil, map[string]error{image2: errDisk, image3: errDisk})
	if _, ok, err := (providerPorts{r.m}).QueryImage(t.Context(), testOTAPeer, req); ok || !errors.Is(err, errDisk) {
		t.Fatalf("QueryImage = %v, %v; want the failed read", ok, err)
	}
	req.RequestorCanConsent = nil
	if _, ok, err := (providerPorts{r.m}).QueryImage(t.Context(), testOTAPeer, req); ok || err != nil {
		t.Fatalf("QueryImage = %v, %v; want no image for a node without a consent, whatever the store holds", ok, err)
	}
}
