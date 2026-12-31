// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const scriptURL = "javascript:alert(1)"

// TestVendorLandingPageIsAWebURL: a landing page that is no http or https URL
// is cleared whether the ledger, the store or a seed names it, and what the
// ledger answered is stored cleared.
func TestVendorLandingPageIsAWebURL(t *testing.T) {
	t.Parallel()
	const id = 4447
	record := vendorRecord(id, "Acme")
	record["vendorLandingPageURL"] = scriptURL
	held := []VendorInfo{{VendorID: id, VendorName: "Acme", VendorLandingPageURL: scriptURL}}
	for name, open := range map[string]func(*vendorRig) *VendorInfoService{
		"ledger": func(r *vendorRig) *VendorInfoService {
			r.mock.addResponse(vendorsPath, vendorsPage(record))
			return r.open(t, nil)
		},
		"store": func(r *vendorRig) *VendorInfoService {
			b, err := json.Marshal(held)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.store.Save(context.Background(), b); err != nil {
				t.Fatal(err)
			}
			return r.open(t, func(o *VendorInfoOptions) { o.Offline = true })
		},
		"seed": func(r *vendorRig) *VendorInfoService {
			return r.open(t, func(o *VendorInfoOptions) {
				o.Offline, o.Seed = true, &VendorSeed{ExpectedCount: 1, Vendors: held}
			})
		},
	} {
		r := newVendorRig()
		v, ok := open(r).InfoFor(id)
		if !ok || v.VendorName != "Acme" || v.VendorLandingPageURL != "" {
			t.Errorf("%s: InfoFor = %+v, %v, want Acme without a landing page", name, v, ok)
		}
		if name == "ledger" && r.stored(t)[0].VendorLandingPageURL != "" {
			t.Error("the store holds the landing page")
		}
	}
	if held[0].VendorLandingPageURL != scriptURL {
		t.Error("the caller's seed was changed")
	}
}

// TestProductURLsAreWebURLs: every URL of a ProductInfo is an http or https URL
// or "".
func TestProductURLsAreWebURLs(t *testing.T) {
	t.Parallel()
	r := newVendorRig()
	r.mock.addResponse(vendorsPath, vendorsPage())
	r.mock.addResponse("/dcl/model/models/4447/1", map[string]any{"model": map[string]any{
		"vid": 4447, "pid": 1, "deviceTypeId": 10, "productName": "Lock", "schemaVersion": 0,
		"commissioningCustomFlowUrl": scriptURL, "commissioningFallbackUrl": scriptURL, "userManualUrl": scriptURL, "supportUrl": scriptURL,
		"productUrl": scriptURL, "lsfUrl": scriptURL, "enhancedSetupFlowTCUrl": scriptURL, "maintenanceUrl": scriptURL,
	}})
	p, ok, err := r.open(t, nil).ProductInfoFor(context.Background(), 4447, 1)
	if err != nil || !ok || p.ProductName != "Lock" {
		t.Fatalf("ProductInfoFor = %+v, %v, %v", p, ok, err)
	}
	v, urls := reflect.ValueOf(p), 0
	for i := range v.NumField() {
		if name := v.Type().Field(i).Name; strings.HasSuffix(name, "URL") {
			urls++
			if got := v.Field(i).String(); got != "" {
				t.Errorf("%s = %q, want it cleared", name, got)
			}
		}
	}
	if urls != 8 {
		t.Errorf("a ProductInfo has %d URLs, the record above states 8", urls)
	}
}

// TestReleaseNotesIsAWebURL: a ledger record's release notes are an http or
// https URL or "".
func TestReleaseNotesIsAWebURL(t *testing.T) {
	t.Parallel()
	if got := (rawSoftwareVersion{ReleaseNotesURL: scriptURL}).mapped().ReleaseNotesURL; got != "" {
		t.Errorf("ReleaseNotesURL = %q, want it cleared", got)
	}
}
