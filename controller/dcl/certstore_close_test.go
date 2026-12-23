// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/dcl"
)

// heldLedger answers the first requests with the fake ledger's and holds every
// later one until its context ends.
type heldLedger struct {
	inner http.RoundTripper
	free  int
	held  chan struct{}
}

func (h *heldLedger) RoundTrip(r *http.Request) (*http.Response, error) {
	if h.free > 0 {
		h.free--
		return h.inner.RoundTrip(r)
	}
	close(h.held)
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// TestUpdateCutShort: Close cancels an update a caller started, which ends with
// ErrStoreClosed and saves nothing; one whose caller's context ends returns its
// error and keeps what it fetched.
func TestUpdateCutShort(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		cut   func(s *CertificateStore, cancel context.CancelFunc)
		want  error
		saved bool
	}{
		"by Close":      {func(s *CertificateStore, _ context.CancelFunc) { s.Close() }, ErrStoreClosed, false},
		"by its caller": {func(_ *CertificateStore, cancel context.CancelFunc) { cancel() }, context.Canceled, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &dclCertSvcFetch{}
				f.add(dclCertSvcRootListPath, dclCertSvcRootList())
				store := &dcl.MemoryStore{}
				ledger := &heldLedger{inner: f, free: 1, held: make(chan struct{})}
				s := openStore(t, CertificateOptions{Client: &dcl.Client{HTTPClient: &http.Client{Transport: ledger}}, Store: store, UpdateInterval: -1})
				before, err := store.Load(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				// The list and the first root's certificates, not the second's.
				f.addMocks("")
				ledger.free = 2
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ended := make(chan error, 1)
				go func() { ended <- s.Update(ctx, false) }()
				<-ledger.held
				if n := len(s.Certificates()); n != 1 {
					t.Fatalf("%d certificates before the cut, want one", n)
				}
				c.cut(s, cancel)
				if err := <-ended; !errors.Is(err, c.want) {
					t.Errorf("Update = %v, want %v", err, c.want)
				}
				after, err := store.Load(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if saved := !bytes.Equal(before, after); saved != c.saved {
					t.Errorf("saved %v, want %v", saved, c.saved)
				}
			})
		})
	}
}
