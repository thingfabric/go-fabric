// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package snapshot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/dcl"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

var testNow = time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

// cdSignerDER is the embedded certificate of the CSA's "Certification
// Declaration Signing Key 001", which the CSA CD root signed, and its key.
func cdSignerDER(t *testing.T) (der []byte, skid string, key *ecdsa.PublicKey) {
	t.Helper()
	const id = "FE343F959947763B61EE4539131338494FE67D8E"
	der, err := os.ReadFile(filepath.Join("data", CDSignerDir, id+".der"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := hex.DecodeString(id)
	k, err := attestation.VerifyCDSignerCertificate(der, raw)
	if err != nil {
		t.Fatal(err)
	}
	return der, id, k
}

func entry(dir, skid string, der []byte, kind string) Entry {
	sum := sha256.Sum256(der)
	return Entry{File: dir + "/" + skid + ".der", SHA256: hex.EncodeToString(sum[:]), SubjectKeyID: skid, Kind: kind}
}

func mapFS(t *testing.T, src Source, files map[string][]byte) fstest.MapFS {
	t.Helper()
	b, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	m := fstest.MapFS{SourceFile: {Data: b}}
	for name, data := range files {
		m[name] = &fstest.MapFile{Data: data}
	}
	return m
}

func section(entries ...Entry) Section { return Section{ExpectedCount: len(entries), Entries: entries} }

// TestEmbedded: the committed snapshot loads without a malformed entry,
// names its ledger and holds CD signers (the official set is
// internal/dclfetch's TestEmbeddedHoldsCDSignerKeyIDs).
func TestEmbedded(t *testing.T) {
	s, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	paas, cds := s.Len()
	src := s.Source()
	if src.Ledger == "" || src.BuiltAt.IsZero() || paas != src.PAA.ExpectedCount || paas == 0 {
		t.Fatalf("source %s at %s: %d PAAs of %d", src.Ledger, src.BuiltAt, paas, src.PAA.ExpectedCount)
	}
	if cds != src.CDSigners.ExpectedCount || cds == 0 {
		t.Fatalf("%d CD signers of %d", cds, src.CDSigners.ExpectedCount)
	}
	for _, e := range src.PAA.Entries {
		skid, _ := hex.DecodeString(e.SubjectKeyID)
		if p, ok := s.PAA(context.Background(), skid); !ok || !p.Production || !p.FetchedAt.Equal(src.BuiltAt) {
			t.Errorf("PAA %s: %+v %v", e.SubjectKeyID, p.Production, ok)
		}
	}
}

// TestLoad: the per-entry rules of #consumeCertSeed.
func TestLoad(t *testing.T) {
	paaSKID := strings.ToUpper(hex.EncodeToString(secattestation.TestPAAFFF1SKID))
	cdDER, cdSKID, cdKey := cdSignerDER(t)
	good := entry(PAADir, paaSKID, secattestation.TestPAAFFF1Cert, KindProduction)
	cd := entry(CDSignerDir, cdSKID, cdDER, KindProduction)
	files := map[string][]byte{good.File: secattestation.TestPAAFFF1Cert, cd.File: cdDER}

	s, err := LoadAt(mapFS(t, Source{Ledger: "l", BuiltAt: testNow, PAA: section(good), CDSigners: section(cd)}, files), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := s.PAA(context.Background(), secattestation.TestPAAFFF1SKID); !ok || !p.Production || !p.FetchedAt.Equal(testNow) {
		t.Fatalf("PAA %+v %v", p, ok)
	}
	skid, _ := hex.DecodeString(cdSKID)
	if k, ok := s.CDSigner(context.Background(), skid); !ok || !k.Equal(cdKey) {
		t.Fatal("CD signer missing")
	}
	if s.AcceptsTestCertificates() {
		t.Fatal("a snapshot accepts test certificates")
	}

	// No SOURCE: no snapshot, no error.
	if s, err := load(fstest.MapFS{}, testNow); err != nil || s.Source().Ledger != "" {
		t.Fatalf("empty: %v", err)
	}

	// Skipped: a test entry, an expired one, a SKID that is not the DER's.
	test := entry(PAADir, paaSKID, secattestation.TestPAAFFF1Cert, KindTest)
	expired := good
	expired.NotAfter = testNow.Add(-time.Hour).Format(time.RFC3339)
	wrongSKID := entry(PAADir, strings.Repeat("AB", 20), secattestation.TestPAAFFF1Cert, KindProduction)
	f2 := map[string][]byte{wrongSKID.File: secattestation.TestPAAFFF1Cert, good.File: secattestation.TestPAAFFF1Cert}
	s, err = load(mapFS(t, Source{PAA: section(test, expired, wrongSKID)}, f2), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Len(); n != 0 || s.Skipped() != 3 {
		t.Fatalf("%d PAAs loaded, %d skipped", n, s.Skipped())
	}

	// Skipped: a key identifier loaded before.
	s, err = load(mapFS(t, Source{PAA: section(good, good)}, files), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Len(); n != 1 || s.Skipped() != 1 {
		t.Fatalf("a repeated entry: %d PAAs loaded, %d skipped, want 1 and 1", n, s.Skipped())
	}

	// Malformed: the load of the kind stops; what came before is kept.
	bad := good
	bad.SHA256 = strings.Repeat("0", 64)
	other := entry(PAADir, strings.Repeat("CD", 20), cdDER, KindProduction)
	s, err = load(mapFS(t, Source{PAA: section(good, bad), CDSigners: section(cd)}, files), testNow)
	if !errors.Is(err, ErrMalformed) {
		t.Fatalf("SHA-256 mismatch: %v", err)
	}
	if n, c := s.Len(); n != 1 || c != 1 {
		t.Fatalf("after the malformed entry: %d PAAs, %d CD signers", n, c)
	}
	for name, sec := range map[string]Section{
		"missing file":   section(other),
		"bad shape":      section(Entry{File: "elsewhere/x.der", SubjectKeyID: paaSKID, Kind: KindProduction}),
		"bad kind":       section(Entry{File: good.File, SHA256: good.SHA256, SubjectKeyID: paaSKID, Kind: "dev"}),
		"count mismatch": {ExpectedCount: 2, Entries: []Entry{good}},
	} {
		if _, err := load(mapFS(t, Source{PAA: sec}, files), testNow); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := load(fstest.MapFS{SourceFile: {Data: []byte("{")}}, testNow); err == nil {
		t.Fatal("an unreadable SOURCE loaded")
	}
}

// TestSnapshotIsNoRevocationSource: the snapshot checks no revocation —
// it embeds attestation.NoRevocationCheck and answers "not revoked" for
// every certificate, so the online store keeps the CRL path (Matter PKI
// Certificate Policy §1.4.5, §4.9.6).
func TestSnapshotIsNoRevocationSource(t *testing.T) {
	var store attestation.PAAStore = &Snapshot{}
	if revoked, err := store.IsRevoked(context.Background(), []byte{1}, []byte{1}, nil); revoked || err != nil {
		t.Fatalf("the snapshot answered a revocation question: %v %v", revoked, err)
	}
}

// TestEmbeddedRootsAreTheProductionLedgers: the embedded snapshot hands an
// online store every root it loaded, under the ledger that store asks by
// default, so that a withdrawal there reaches them.
func TestEmbeddedRootsAreTheProductionLedgers(t *testing.T) {
	t.Parallel()
	s, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	ledger, roots := s.Roots()
	if paas, _ := s.Len(); len(roots) != paas || paas == 0 {
		t.Errorf("%d roots of %d loaded PAAs", len(roots), paas)
	}
	if ledger != dcl.ProductionURL {
		t.Errorf("the roots are from %s, want %s", ledger, dcl.ProductionURL)
	}
	for id, root := range roots {
		if have, ok := s.PAA(t.Context(), []byte(id)); !ok || !bytes.Equal(have.DER, root.DER) {
			t.Errorf("root %s is not the one PAA answers with", id)
		}
	}
}
