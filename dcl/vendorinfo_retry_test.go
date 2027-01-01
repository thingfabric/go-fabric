// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"net/http"
	"testing"
	"time"
)

// TestFailedVendorRefreshIsTriedAgainSoon: a service started without the ledger
// has the vendors minutes after the ledger answers again, and the next refresh is
// due a day later.
func TestFailedVendorRefreshIsTriedAgainSoon(t *testing.T) {
	t.Parallel()
	r := newVendorRig()
	r.mock.addResponse(vendorsPath, vendorsPage(vendorRecord(4447, "Acme")))
	gone := &http.Client{Transport: failingTransport{}}
	s := r.open(t, func(o *VendorInfoOptions) { o.Client.HTTPClient, gone = gone, o.Client.HTTPClient })
	s.client.HTTPClient = gone // the ledger is back
	r.clock.Advance(75 * time.Second)
	waitFor(t, func() bool { _, ok := s.InfoFor(4447); return ok })
	s.running.Wait()
	if got := r.clock.Armed(); len(got) != 1 || got[0] != DefaultVendorUpdateInterval {
		t.Fatalf("the next refresh after a good one is due in %v, want a day", got)
	}
}
