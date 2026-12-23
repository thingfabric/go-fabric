// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational_test

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// TestSessionCounts pins the grouping the sessions.open gauge reads
// (contract.MetricSessionsOpen, #824): live sessions by PASE mark and
// fabric, ordered by fabric and then PASE before CASE; a PASE session
// adopted onto a fabric counts under that fabric and stays PASE; an id a
// handshake only reserved is not counted; a closed session leaves its
// group.
func TestSessionCounts(t *testing.T) {
	t.Parallel()
	m := operational.NewManager()
	if got := m.SessionCounts(); len(got) != 0 {
		t.Fatalf("SessionCounts on an empty table = %v, want none", got)
	}
	secret := make([]byte, 16)
	for i := range secret {
		secret[i] = byte(i + 7)
	}
	keys := func(seed byte) sigma.SessionKeys {
		var k sigma.SessionKeys
		for i := range k.I2RKey {
			k.I2RKey[i] = seed + byte(i)
			k.R2IKey[i] = seed + byte(i) + 50
		}
		return k
	}

	pase, err := openPaseFresh(m, 1, 2, 0, secret)
	if err != nil {
		t.Fatalf("OpenFromPase: %v", err)
	}
	adopted, err := openPaseFresh(m, 1, 3, 0, secret)
	if err != nil {
		t.Fatalf("OpenFromPase: %v", err)
	}
	if err := m.AdoptFabricIndex(adopted.SessionID(), 2); err != nil {
		t.Fatalf("AdoptFabricIndex: %v", err)
	}
	if _, err := openSigmaFresh(m, 2, 100, 200, keys(1)); err != nil {
		t.Fatalf("OpenFromSigma: %v", err)
	}
	if _, err := openSigmaFresh(m, 2, 100, 201, keys(2)); err != nil {
		t.Fatalf("OpenFromSigma: %v", err)
	}
	if _, err := openSigmaFresh(m, 1, 100, 202, keys(3)); err != nil {
		t.Fatalf("OpenFromSigma: %v", err)
	}
	// A reserved id names neither a type nor a fabric.
	if _, err := m.AllocateStake(); err != nil {
		t.Fatalf("AllocateStake: %v", err)
	}

	want := []operational.SessionCount{
		{PASE: true, FabricIndex: 0, Sessions: 1},
		{PASE: false, FabricIndex: 1, Sessions: 1},
		{PASE: true, FabricIndex: 2, Sessions: 1},
		{PASE: false, FabricIndex: 2, Sessions: 2},
	}
	if got := m.SessionCounts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("SessionCounts = %+v, want %+v", got, want)
	}

	if err := m.Close(pase.SessionID()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	want = want[1:]
	if got := m.SessionCounts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("SessionCounts after closing the PASE session = %+v, want %+v", got, want)
	}
}
