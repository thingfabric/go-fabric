// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package snapshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
)

// VendorsFile is the snapshot's vendor list: the vendor records of the
// ledger, so a vendor id resolves to a name without the network.
const VendorsFile = "vendors.json"

// Vendor is one vendor — matter.js VendorInfo
// (packages/protocol/src/dcl/DclVendorInfoService.ts:41-48 at db021da0),
// the ledger's vendor record normalised (:390-400).
type Vendor struct {
	ID                   datatype.VendorID
	Name                 string
	CompanyLegalName     string
	CompanyPreferredName string
	LandingPageURL       string
	Creator              string
}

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

// staticVendors are the vendors known without the ledger — matter.js
// STATIC_VENDORS (DclVendorInfoService.ts:136-158 at db91886c): the test
// vendor ids of the specification (0xFFF1–0xFFF4) and Nabu Casa. A ledger
// record of the same id takes precedence.
func staticVendors() []Vendor {
	out := make([]Vendor, 0, 5)
	for _, id := range []datatype.VendorID{0xFFF1, 0xFFF2, 0xFFF3, 0xFFF4} {
		out = append(out, Vendor{
			ID: id, Name: "Test Vendor", CompanyLegalName: "Test Vendor Inc.", CompanyPreferredName: "Test Vendor",
			LandingPageURL: "https://test.example.com", Creator: "System",
		})
	}
	return append(out, Vendor{
		ID: 4939, Name: "Nabu Casa", CompanyLegalName: "Nabu Casa, Inc.", CompanyPreferredName: "Nabu Casa",
		LandingPageURL: "https://www.nabucasa.com", Creator: "System",
	})
}

// loadVendors reads the vendor list of fsys over the static vendors, as
// #consumeVendorSeed does (DclVendorInfoService.ts:405-445 at db91886c):
// an entry without a numeric id, without a name or of another kind than
// production or test stops the list there ([ErrMalformed]; the entries
// before it are kept). No file is the static vendors alone.
func (s *Snapshot) loadVendors(fsys fs.FS) error {
	s.vendors = map[datatype.VendorID]Vendor{}
	for _, v := range staticVendors() {
		s.vendors[v.ID] = v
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
		id := datatype.VendorID(*e.VendorID)
		s.vendors[id] = Vendor{
			ID: id, Name: e.VendorName, CompanyLegalName: e.CompanyLegalName, CompanyPreferredName: e.CompanyPreferredName,
			LandingPageURL: e.VendorLandingPageURL, Creator: e.Creator,
		}
		s.seed.Vendors = append(s.seed.Vendors, dcl.VendorInfo{
			VendorID: id, VendorName: e.VendorName, CompanyLegalName: e.CompanyLegalName, CompanyPreferredName: e.CompanyPreferredName,
			VendorLandingPageURL: e.VendorLandingPageURL, Creator: e.Creator,
		})
	}
	return nil
}

// VendorSeed is the snapshot's vendor list as a seed of
// dcl.VendorInfoService (matter.js DclVendorInfoService's seed option,
// DclVendorInfoService.ts:405-456 at db91886c): the ledger's records it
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
// DclVendorInfoService.vendors (DclVendorInfoService.ts:228-231 at
// db91886c), offline.
func (s *Snapshot) Vendors() []Vendor {
	out := make([]Vendor, 0, len(s.vendors))
	for _, v := range s.vendors {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b Vendor) int { return int(a.ID) - int(b.ID) })
	return out
}

// Vendor is the vendor of id; false when the snapshot knows none —
// DclVendorInfoService.infoFor (:221-224).
func (s *Snapshot) Vendor(id datatype.VendorID) (Vendor, bool) {
	v, ok := s.vendors[id]
	return v, ok
}
