// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"testing/fstest"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/dcl/snapshot"
)

// TestTrustRefusesAMalformedSnapshot (go-fabric#667): a snapshot entry
// that does not load is an error in development as in production, with
// the store of the entries loaded until then beside it; only the
// development store accepts test certificates.
func TestTrustRefusesAMalformedSnapshot(t *testing.T) {
	t.Parallel()
	malformed := func() (*snapshot.Snapshot, error) {
		s, err := snapshot.Load(fstest.MapFS{})
		if err != nil {
			t.Fatal(err)
		}
		return s, fmt.Errorf("%w: a test entry", snapshot.ErrMalformed)
	}
	for _, mode := range []attestation.TrustMode{attestation.Production, attestation.Development} {
		trust, err := trustFrom(mode, TrustOptions{}, malformed)
		if !errors.Is(err, snapshot.ErrMalformed) {
			t.Fatalf("%v: %v, want snapshot.ErrMalformed", mode, err)
		}
		if trust == nil {
			t.Fatalf("%v: no store beside the error", mode)
		}
		if got, want := trust.AcceptsTestCertificates(), mode == attestation.Development; got != want {
			t.Fatalf("%v: AcceptsTestCertificates %v, want %v", mode, got, want)
		}
	}
	unloadable := func() (*snapshot.Snapshot, error) { return nil, errors.New("unreadable") }
	if trust, err := trustFrom(attestation.Development, TrustOptions{}, unloadable); err == nil || trust != nil {
		t.Fatalf("an unreadable snapshot: %v, %v; want an error and no store", trust, err)
	}
}

// TestTrustModes (go-fabric#667): the embedded snapshot loads in both
// checking modes, the development store alone accepts test certificates,
// None is no store, and an unnamed mode is ErrConfiguration.
func TestTrustModes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode     attestation.TrustMode
		test, ok bool
	}{
		{attestation.Production, false, true},
		{attestation.Development, true, true},
	} {
		trust, err := Trust(tc.mode, TrustOptions{})
		if err != nil || trust == nil {
			t.Fatalf("Trust(%v) = %v, %v", tc.mode, trust, err)
		}
		if trust.AcceptsTestCertificates() != tc.test {
			t.Fatalf("Trust(%v).AcceptsTestCertificates() = %v, want %v", tc.mode, !tc.test, tc.test)
		}
	}
	// None is a store without roots, made without reading the snapshot.
	if trust, err := trustFrom(attestation.None, TrustOptions{}, func() (*snapshot.Snapshot, error) {
		t.Fatal("Trust(None) read the snapshot")
		return nil, nil
	}); err != nil || trust.AcceptsTestCertificates() {
		t.Fatalf("Trust(None) = %v, %v", trust, err)
	}
	// An unset mode and one out of range are ErrConfiguration and no
	// store: never the test roots, never the Unchecked store.
	var unset attestation.TrustMode
	for _, mode := range []attestation.TrustMode{unset, attestation.TrustMode(99)} {
		if trust, err := Trust(mode, TrustOptions{}); !errors.Is(err, ErrConfiguration) || trust != nil {
			t.Fatalf("Trust(%v) = %v, %v; want ErrConfiguration and no store", mode, trust, err)
		}
	}
}

// TestCheckRequiredTakesTheUncheckedStore: a Config without a trust store
// is ErrConfiguration; the store of None, which checks no chain, is a
// named choice New accepts.
func TestCheckRequiredTakesTheUncheckedStore(t *testing.T) {
	t.Parallel()
	db := &sql.DB{}
	if err := checkRequired(&Config{Version: Matter16, DB: db}); !errors.Is(err, ErrConfiguration) {
		t.Fatalf("no Attestation: %v, want ErrConfiguration", err)
	}
	none, err := Trust(attestation.None, TrustOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRequired(&Config{Version: Matter16, DB: db, Attestation: none}); err != nil {
		t.Fatalf("Attestation = Trust(None): %v", err)
	}
}
