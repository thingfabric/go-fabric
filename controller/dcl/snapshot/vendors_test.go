// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package snapshot_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"thingfabric.dev/go-fabric/controller/dcl/snapshot"
	"thingfabric.dev/go-fabric/dcl"
)

// TestVendors: the embedded snapshot names the ledger's vendors offline
// over matter.js's static vendors, in id order; a vendor list with an
// entry of no name stops there, keeping the entries before it.
func TestVendors(t *testing.T) {
	t.Parallel()
	s, err := snapshot.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	vs := s.Vendors()
	if len(vs) < 100 {
		t.Fatalf("%d vendors embedded", len(vs))
	}
	for i := 1; i < len(vs); i++ {
		if vs[i-1].VendorID >= vs[i].VendorID {
			t.Fatalf("vendors out of order at %d: %d, %d", i, vs[i-1].VendorID, vs[i].VendorID)
		}
	}
	if v, ok := s.Vendor(0xFFF1); !ok || v.VendorName != "Test Vendor" {
		t.Fatalf("0xFFF1: %+v (%v)", v, ok)
	}
	if v, ok := s.Vendor(1); !ok || v.VendorName == "" {
		t.Fatalf("vendor 1: %+v (%v)", v, ok)
	}
	broken := fstest.MapFS{snapshot.VendorsFile: {Data: []byte(`{"expectedCount":2,"entries":[
		{"vendorId":7,"vendorName":"Seven","kind":"production"},
		{"vendorId":8,"vendorName":"","kind":"production"}]}`)}}
	s, err = snapshot.Load(broken)
	if !errors.Is(err, snapshot.ErrMalformed) {
		t.Fatalf("a nameless vendor: %v, want ErrMalformed", err)
	}
	if _, ok := s.Vendor(7); !ok {
		t.Fatal("the entry before the malformed one was dropped")
	}
	if _, ok := s.Vendor(8); ok {
		t.Fatal("the malformed entry was kept")
	}
	empty, err := snapshot.Load(fstest.MapFS{})
	if err != nil || len(empty.Vendors()) != 5 {
		t.Fatalf("no vendor list: %d vendors (%v), want the 5 static ones", len(empty.Vendors()), err)
	}
}

// TestVendorLandingPageIsAWebURL: a landing page that is no http or https URL
// is cleared, in the vendor list and in the seed.
func TestVendorLandingPageIsAWebURL(t *testing.T) {
	t.Parallel()
	s, err := snapshot.Load(fstest.MapFS{snapshot.VendorsFile: {Data: []byte(`{"expectedCount":1,"entries":[
		{"vendorId":7,"vendorName":"Seven","vendorLandingPageURL":"javascript:alert(1)","kind":"production"}]}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Vendor(7); !ok || v.VendorLandingPageURL != "" {
		t.Errorf("vendor 7: %+v (%v), want no landing page", v, ok)
	}
	if v := s.VendorSeed().Vendors[0]; v.VendorLandingPageURL != "" {
		t.Errorf("the seed: %+v, want no landing page", v)
	}
}

// TestVendorSeed: the embedded vendor list is a seed of
// dcl.VendorInfoService — its own records only, the static vendors left
// to the service, its expected count the file's; a service seeded with it
// offline resolves the vendors without the ledger.
func TestVendorSeed(t *testing.T) {
	t.Parallel()
	s, err := snapshot.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	seed := s.VendorSeed()
	if seed == nil || len(seed.Vendors) == 0 || seed.ExpectedCount != len(seed.Vendors) {
		t.Fatalf("seed %+v", seed)
	}
	for _, v := range seed.Vendors {
		if v.Creator == "System" {
			t.Fatalf("a static vendor in the seed: %+v", v)
		}
	}
	svc, err := dcl.NewVendorInfoService(context.Background(), dcl.VendorInfoOptions{Offline: true, Seed: seed})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	first := seed.Vendors[0]
	if v, ok := svc.InfoFor(first.VendorID); !ok || v.VendorName != first.VendorName {
		t.Fatalf("InfoFor(%d) = %+v, %v", first.VendorID, v, ok)
	}
}
