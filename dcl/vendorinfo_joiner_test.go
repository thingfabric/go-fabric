// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// TestVendorInfoJoinerSharesTheOutcome: an Update that finds a refresh
// running waits for it and answers what it answered, a failure included, as
// matter.js's second caller awaits the first one's fetch
// (packages/protocol/src/dcl/DclVendorInfoService.ts:243-256 at effbe2151);
// a waiter whose own context ends answers that. One fetch, one notification.
func TestVendorInfoJoinerSharesTheOutcome(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		transport func(r *vendorRig) http.RoundTripper
		failed    bool
	}{
		"fails":    {transport: func(*vendorRig) http.RoundTripper { return failingTransport{} }, failed: true},
		"succeeds": {transport: func(r *vendorRig) http.RoundTripper { return r.mock }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newVendorRig()
				r.mock.addResponse(vendorsPath, vendorsPage(vendorRecord(4447, "Acme")))
				s := r.open(t, func(o *VendorInfoOptions) { o.UpdateInterval = -1 })
				gate := &gatedTransport{inner: tc.transport(r), gate: make(chan struct{}), entered: make(chan struct{}, 4)}
				s.client.HTTPClient = &http.Client{Transport: gate}
				var told atomic.Int32
				defer s.Observe(func(context.Context, VendorUpdate) { told.Add(1) })()

				starter, joiner := make(chan error, 1), make(chan error, 1)
				go func() { starter <- s.Update(context.Background()) }()
				<-gate.entered
				ended, cancel := context.WithCancel(context.Background())
				cancel()
				if err := s.Update(ended); !errors.Is(err, context.Canceled) {
					t.Errorf("a waiter whose context ended = %v, want context.Canceled", err)
				}
				go func() { joiner <- s.Update(context.Background()) }()
				synctest.Wait() // the joiner waits for the refresh
				close(gate.gate)
				first, second := <-starter, <-joiner
				if (first != nil) != tc.failed || !errors.Is(second, first) {
					t.Errorf("Update = %v, the one that joined it %v; failed want %v for both", first, second, tc.failed)
				}
				if n := gate.calls.Load(); n != 1 {
					t.Errorf("%d fetches, want 1", n)
				}
				if n := told.Load(); n != 1 {
					t.Errorf("%d notifications, want 1", n)
				}
				if _, ok := s.InfoFor(4447); !ok {
					t.Error("the vendors known before are gone")
				}
			})
		})
	}
}
