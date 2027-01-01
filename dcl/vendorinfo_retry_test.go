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
	// The refresh fell due within the 75 s, so the day began up to that much earlier.
	if got := r.clock.Armed(); len(got) != 1 || got[0] > DefaultVendorUpdateInterval || got[0] <= DefaultVendorUpdateInterval-75*time.Second {
		t.Fatalf("the next refresh after a good one is due in %v, want a day", got)
	}
}

// TestEmptyVendorAnswerKeepsTheStoredList: an answer without a vendor this
// client can read replaces no stored list, also over a restart.
func TestEmptyVendorAnswerKeepsTheStoredList(t *testing.T) {
	t.Parallel()
	unread := vendorRecord(4447, "Acme")
	unread["schemaVersion"] = 7
	for name, answer := range map[string]map[string]any{"no record": vendorsPage(), "an unknown schema version": vendorsPage(unread)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newVendorRig()
			r.mock.addResponse(vendorsPath, vendorsPage(vendorRecord(4447, "Acme")))
			r.open(t, nil).Close()
			r.mock = &dclClientMockFetch{}
			r.mock.addResponse(vendorsPath, answer)
			s := r.open(t, nil)
			if err := s.Update(t.Context()); err == nil {
				t.Error("the empty answer is a good refresh")
			}
			if got := r.stored(t); len(got) != 1 {
				t.Fatalf("%d vendors stored, want the one of before", len(got))
			}
		})
	}
}
