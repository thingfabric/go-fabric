// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package snapshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/dclseam"
)

// VendorsFile is the snapshot's vendor list: the vendor records of the
// ledger, so a vendor id resolves to a name without the network.
const VendorsFile = "vendors.json"

// vendorSeed is the file's form — matter.js SeedSource of VendorEntry
// (packages/protocol/src/dcl/SeedTypes.ts:7-11, :24-32).
type vendorSeed struct {
	BuiltAt       string        `json:"builtAt"`
	ExpectedCount int           `json:"expectedCount"`
	Entries       []vendorEntry `json:"entries"`
}

type vendorEntry struct {
	VendorID             *int   `json:"vendorId"`
	VendorName           string `json:"vendorName"`
	CompanyLegalName     string `json:"companyLegalName,omitempty"`
	CompanyPreferredName string `json:"companyPreferredName,omitempty"`
	VendorLandingPageURL string `json:"vendorLandingPageURL,omitempty"`
	Creator              string `json:"creator,omitempty"`
	Kind                 string `json:"kind"`
}

// loadVendors reads the vendor list of fsys over the static vendors
// (dcl.StaticVendors; a ledger record of the same id takes precedence), as
// #consumeVendorSeed does (DclVendorInfoService.ts:405-445 at 2fc8945be):
// an entry without a numeric id, without a name or of another kind than
// production or test stops the list there ([ErrMalformed]; the entries
// before it are kept). No file is the static vendors alone.
func (s *Snapshot) loadVendors(fsys fs.FS) error {
	s.vendors = map[datatype.VendorID]dcl.VendorInfo{}
	for _, v := range dcl.StaticVendors() {
		s.vendors[v.VendorID] = v
	}
	b, err := fs.ReadFile(fsys, VendorsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var seed vendorSeed
	if err := json.Unmarshal(b, &seed); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrMalformed, VendorsFile, err)
	}
	s.seed = &dcl.VendorSeed{BuiltAt: seed.BuiltAt, ExpectedCount: seed.ExpectedCount}
	for _, e := range seed.Entries {
		if e.VendorID == nil || *e.VendorID < 0 || *e.VendorID > 0xFFFF || e.VendorName == "" || (e.Kind != KindProduction && e.Kind != KindTest) {
			return fmt.Errorf("%w: %s: invalid vendor entry shape %+v", ErrMalformed, VendorsFile, e)
		}
		v := dcl.VendorInfo{
			VendorID: datatype.VendorID(*e.VendorID), VendorName: e.VendorName, CompanyLegalName: e.CompanyLegalName,
			CompanyPreferredName: e.CompanyPreferredName, VendorLandingPageURL: dclseam.WebURL(e.VendorLandingPageURL), Creator: e.Creator,
		}
		s.vendors[v.VendorID] = v
		s.seed.Vendors = append(s.seed.Vendors, v)
	}
	return nil
}

// VendorSeed is the snapshot's vendor list as a seed of
// dcl.VendorInfoService (matter.js DclVendorInfoService's seed option,
// DclVendorInfoService.ts:405-456 at 2fc8945be): the ledger's records it
// was built with, without the static vendors; nil when the snapshot has
// no vendor list.
func (s *Snapshot) VendorSeed() *dcl.VendorSeed {
	if s.seed == nil {
		return nil
	}
	seed := *s.seed
	seed.Vendors = slices.Clone(s.seed.Vendors)
	return &seed
}

// Vendors is every vendor the snapshot knows — the ledger's records it
// was built with over matter.js's static vendors — in id order: matter.js
// DclVendorInfoService.vendors (DclVendorInfoService.ts:229-232 at
// 2fc8945be), offline.
func (s *Snapshot) Vendors() []dcl.VendorInfo {
	out := make([]dcl.VendorInfo, 0, len(s.vendors))
	for _, v := range s.vendors {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b dcl.VendorInfo) int { return int(a.VendorID) - int(b.VendorID) })
	return out
}

// Vendor is the vendor of id; false when the snapshot knows none —
// DclVendorInfoService.infoFor (DclVendorInfoService.ts:221-224).
func (s *Snapshot) Vendor(id datatype.VendorID) (dcl.VendorInfo, bool) {
	v, ok := s.vendors[id]
	return v, ok
}
