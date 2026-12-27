// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

// Package dclfetch refreshes the offline DCL trust set of
// controller/dcl/snapshot from the ledger: the work of
// `make update-dcl-snapshot` (script/dclsnapshot). It writes the snapshot's
// files — the DER certificates, the SOURCE manifest and the vendor list —
// in the form controller/dcl/snapshot loads.
//
// It is module-internal: refreshing the committed snapshot is the
// maintainer's review step, not an embedder's operation; an embedder
// reads the snapshot through controller/dcl/snapshot and asks the ledger
// through package dcl.
package dclfetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/controller/dcl/snapshot"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/dclcert"
)

// CDSignerKeyIDs are the key identifiers of the production Certification
// Declaration signers the snapshot fetches: the CSA's five, 001 to 005, the
// official keys of connectedhomeip's DefaultDeviceAttestationVerifier
// (gCdSigningKey001Kid … gCdSigningKey005Kid,
// src/credentials/attestation_verifier/DefaultDeviceAttestationVerifier.cpp:146-256
// at the harness pin 043d5633). matter.js builds in the same five keys
// (packages/protocol/src/certificate/CdSigners.ts:19-43 at 2fc8945be) and asks
// the ledger by key identifier for any other CD signer a declaration names
// (DclCertificateService.ts:1031-1083, lookupCdSigner); the
// ledger has no listing of CD signers, so the set is named here. A CD
// signer missing from it is still fetched online with --dcl.
var CDSignerKeyIDs = []string{
	"FE343F959947763B61EE4539131338494FE67D8E",
	"DD04DB585B214C1C581587E6568DF487B6DDC701",
	"471035E7C04EAAA8BE7C4D4C13E3E4C20995A84B",
	"F68603A3692E981072419EA1E1AB3854BD7795D3",
	"637F2634AD62EAFE6AF662EFB96F6FD2FCBFFC2F",
}

// Fetch builds a snapshot from the ledger client asks into dir — the
// work of `make update-dcl-snapshot`: every approved root certificate
// (RootCertificates, then RootCertificateBySubject, as
// CertificateStore.fetchDclCertificates does) and the CD signers of
// cdSigners (CertificatesBySubjectKeyID), each kept once its DER parses
// as its kind and carries the key identifier the ledger states, written
// as <dir>/paa/<SKID>.der and <dir>/cd-signers/<SKID>.der with the SOURCE
// manifest, then the vendor list ([FetchVendors]). dir's paa/ and
// cd-signers/ are replaced. It is a review step: the diff of dir is read
// before it is committed.
func Fetch(ctx context.Context, client *dcl.Client, cdSigners []string, dir string, now time.Time) (snapshot.Source, error) {
	src := snapshot.Source{Ledger: client.BaseURL, BuiltAt: now.UTC().Truncate(time.Second)}
	if src.Ledger == "" {
		src.Ledger = dcl.ProductionURL
	}
	files := map[string][]byte{}
	refs, err := client.RootCertificates(ctx)
	if err != nil {
		return snapshot.Source{}, fmt.Errorf("snapshot: root certificates: %w", err)
	}
	for _, ref := range refs {
		certs, err := client.RootCertificateBySubject(ctx, ref)
		if err != nil {
			return snapshot.Source{}, fmt.Errorf("snapshot: root %s: %w", ref.SubjectKeyID, err)
		}
		for i := range certs {
			if e, der, ok := entryOf(&certs[i], true, snapshot.PAADir); ok && !hasEntry(src.PAA, e) {
				src.PAA.Entries, files[e.File] = append(src.PAA.Entries, e), der
			}
		}
	}
	for _, skid := range cdSigners {
		certs, err := client.CertificatesBySubjectKeyID(ctx, skid)
		if err != nil {
			return snapshot.Source{}, fmt.Errorf("snapshot: CD signer %s: %w", skid, err)
		}
		for i := range certs {
			if e, der, ok := entryOf(&certs[i], false, snapshot.CDSignerDir); ok && !hasEntry(src.CDSigners, e) {
				src.CDSigners.Entries, files[e.File] = append(src.CDSigners.Entries, e), der
			}
		}
	}
	if len(src.PAA.Entries) == 0 {
		return snapshot.Source{}, errors.New("snapshot: the ledger returned no usable root certificate")
	}
	for _, sec := range []*snapshot.Section{&src.PAA, &src.CDSigners} {
		slices.SortFunc(sec.Entries, func(a, b snapshot.Entry) int { return strings.Compare(a.File, b.File) })
		sec.ExpectedCount = len(sec.Entries)
	}
	for _, sub := range []string{snapshot.PAADir, snapshot.CDSignerDir} {
		if err := os.RemoveAll(filepath.Join(dir, sub)); err != nil {
			return snapshot.Source{}, err
		}
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil { //nolint:gosec // G301: a source tree directory
			return snapshot.Source{}, err
		}
	}
	for name, der := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), der, 0o644); err != nil { //nolint:gosec // G306: public certificates in the source tree
			return snapshot.Source{}, err
		}
	}
	b, err := json.MarshalIndent(src, "", "  ")
	if err != nil {
		return snapshot.Source{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, snapshot.SourceFile), append(b, '\n'), 0o644); err != nil { //nolint:gosec // G306: see above
		return snapshot.Source{}, err
	}
	if _, err := FetchVendors(ctx, client, dir, src.BuiltAt.Format(time.RFC3339)); err != nil {
		return snapshot.Source{}, err
	}
	return src, nil
}

// entryOf is one ledger certificate as a snapshot entry, ok false for one
// that is not usable as a PAA (paa) or a CD signer.
func entryOf(c *dcl.Certificate, paa bool, dir string) (snapshot.Entry, []byte, bool) {
	skid := dclcert.NormalizeKeyID(c.SubjectKeyID)
	if skid == "" {
		return snapshot.Entry{}, nil, false
	}
	der, err := dclcert.PEMToDER(c.PEMCert)
	if err != nil {
		return snapshot.Entry{}, nil, false
	}
	x, err := dclcert.CheckTrustStore(der, paa, skid)
	if err != nil {
		return snapshot.Entry{}, nil, false
	}
	sum := sha256.Sum256(der)
	return snapshot.Entry{
		File: path.Join(dir, skid+".der"), SHA256: hex.EncodeToString(sum[:]), SubjectKeyID: skid, Kind: snapshot.KindProduction,
		NotBefore: x.NotBefore.UTC().Format(time.RFC3339), NotAfter: x.NotAfter.UTC().Format(time.RFC3339),
	}, der, true
}

func hasEntry(sec snapshot.Section, e snapshot.Entry) bool {
	return slices.ContainsFunc(sec.Entries, func(x snapshot.Entry) bool { return x.File == e.File })
}

// vendorSeed is the vendor list's file form as controller/dcl/snapshot
// reads it (its vendorSeed, matter.js SeedSource of VendorEntry,
// packages/protocol/src/dcl/SeedTypes.ts:7-11, :24-32). The two
// declarations are held together by TestFetch, which loads what this
// package writes through snapshot.LoadAt.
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

// FetchVendors writes the ledger's vendor records into dir as
// snapshot.VendorsFile (`make update-dcl-snapshot`, or its -vendors-only
// form): DclClient.fetchAllVendors through [dcl.Client.Vendors], every
// record of schema version 0, in id order, as production entries. It is a
// review step as [Fetch] is.
func FetchVendors(ctx context.Context, client *dcl.Client, dir, builtAt string) (int, error) {
	vendors, err := client.Vendors(ctx)
	if err != nil {
		return 0, fmt.Errorf("snapshot: vendors: %w", err)
	}
	if len(vendors) == 0 {
		return 0, errors.New("snapshot: the ledger returned no vendor")
	}
	slices.SortFunc(vendors, func(a, b dcl.Vendor) int { return int(a.VendorID) - int(b.VendorID) })
	seed := vendorSeed{BuiltAt: builtAt, ExpectedCount: len(vendors), Entries: make([]vendorEntry, 0, len(vendors))}
	for _, v := range vendors {
		if v.VendorName == "" {
			continue
		}
		id := int(v.VendorID)
		seed.Entries = append(seed.Entries, vendorEntry{
			VendorID: &id, VendorName: v.VendorName, CompanyLegalName: v.CompanyLegalName,
			CompanyPreferredName: v.CompanyPreferredName, VendorLandingPageURL: v.VendorLandingPageURL,
			Creator: v.Creator, Kind: snapshot.KindProduction,
		})
	}
	seed.ExpectedCount = len(seed.Entries)
	b, err := json.MarshalIndent(seed, "", "  ")
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(filepath.Join(dir, snapshot.VendorsFile), append(b, '\n'), 0o644); err != nil { //nolint:gosec // G306: public ledger records in the source tree
		return 0, err
	}
	return len(seed.Entries), nil
}
