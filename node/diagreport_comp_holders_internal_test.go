// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/diagreport"
)

// TestCompositionHoldersAreBounded: the recorder keeps the last holder of
// compHolders endpoint numbers and the last UniqueID of as many host keys.
// The one recorded first goes first, whatever changed since; the ones kept
// still report a change of holder and of UniqueID.
func TestCompositionHoldersAreBounded(t *testing.T) {
	t.Parallel()
	rec := newCompRecorder(&Node{}, nil)
	first := make([]diagreport.CompEndpoint, compHolders)
	for i := range first {
		first[i] = diagreport.CompEndpoint{Endpoint: uint16(i + 1), Key: fmt.Sprintf("k%d", i+1), UniqueID: "u"}
	}
	if got := rec.identityLocked(first); len(got) != 0 {
		t.Fatalf("a first assembly changed %v", got)
	}
	// Endpoint 1 is recorded again: it keeps its place, the oldest.
	rec.identityLocked(first[:1])
	// Two more endpoints push out the two oldest, 1 and 2.
	rec.identityLocked([]diagreport.CompEndpoint{{Endpoint: 5001, Key: "k5001", UniqueID: "u"}, {Endpoint: 5002, Key: "k5002", UniqueID: "u"}})
	got := rec.identityLocked([]diagreport.CompEndpoint{
		{Endpoint: 1, Key: "x1", UniqueID: "u"},
		{Endpoint: 2, Key: "x2", UniqueID: "u"},
		{Endpoint: 6, Key: "x6", UniqueID: "u"},
		{Endpoint: 6001, Key: "k7", UniqueID: "v"},
		{Endpoint: 6002, Key: "k1", UniqueID: "v"},
	})
	want := []diagreport.IdentityChange{
		{Endpoint: 6, Kind: diagreport.IdentityReused, Before: "k6", After: "x6"},
		{Endpoint: 6001, Kind: diagreport.IdentityUniqueID, Before: "u", After: "v"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("changes %v, want %v", got, want)
	}
}
