// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dclfetch

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/dcl/snapshot"
	"thingfabric.dev/go-fabric/dcl"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

var testNow = time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

// cdSignerDER is the CSA "Certification Declaration Signing Key 001" of
// the committed snapshot data.
func cdSignerDER(t *testing.T) (der []byte, skid string) {
	t.Helper()
	const id = "FE343F959947763B61EE4539131338494FE67D8E"
	der, err := os.ReadFile(filepath.Join("..", "..", "controller", "dcl", "snapshot", "data", snapshot.CDSignerDir, id+".der"))
	if err != nil {
		t.Fatal(err)
	}
	return der, id
}

func colons(skid string) string {
	var parts []string
	for i := 0; i < len(skid); i += 2 {
		parts = append(parts, skid[i:i+2])
	}
	return strings.Join(parts, ":")
}

// TestFetch: Fetch writes the ledger's roots and the named CD signers
// with a SOURCE and a vendor list that snapshot.LoadAt reads back; an
// unusable root is left out.
func TestFetch(t *testing.T) {
	paaSKID := strings.ToUpper(hex.EncodeToString(secattestation.TestPAAFFF1SKID))
	cdDER, cdSKID := cdSignerDER(t)
	pemOf := func(der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch {
		case r.URL.Path == "/dcl/pki/root-certificates":
			body = map[string]any{"approvedRootCertificates": map[string]any{"schemaVersion": 0, "certs": []map[string]string{
				{"subject": "A", "subjectKeyId": colons(paaSKID)},
				{"subject": "B", "subjectKeyId": colons(strings.Repeat("AB", 20))},
			}}}
		case strings.HasPrefix(r.URL.Path, "/dcl/pki/certificates/A/"):
			body = map[string]any{"approvedCertificates": map[string]any{
				"subject": "A", "subjectKeyId": colons(paaSKID), "schemaVersion": 0,
				"certs": []map[string]any{{"schemaVersion": 0, "pemCert": pemOf(secattestation.TestPAAFFF1Cert), "subjectKeyId": colons(paaSKID), "isRoot": true}},
			}}
		case strings.HasPrefix(r.URL.Path, "/dcl/pki/certificates/B/"):
			// A root whose DER is not the stated key identifier's.
			body = map[string]any{"approvedCertificates": map[string]any{
				"subject": "B", "subjectKeyId": colons(strings.Repeat("AB", 20)), "schemaVersion": 0,
				"certs": []map[string]any{{"schemaVersion": 0, "pemCert": pemOf(secattestation.TestPAANoVIDCert), "subjectKeyId": colons(strings.Repeat("AB", 20)), "isRoot": true}},
			}}
		case r.URL.Path == "/dcl/vendorinfo/vendors":
			body = map[string]any{"vendorInfo": []map[string]any{
				{"vendorID": 0x1234, "vendorName": "Lamps Inc", "companyLegalName": "Lamps Incorporated", "schemaVersion": 0},
			}, "pagination": map[string]any{"next_key": nil}}
		case r.URL.Path == "/dcl/pki/all-certificates":
			body = map[string]any{"certificates": []map[string]any{{
				"schemaVersion": 0, "subjectKeyId": colons(cdSKID),
				"certs": []map[string]any{{"schemaVersion": 0, "pemCert": pemOf(cdDER), "subjectKeyId": colons(cdSKID)}},
			}}}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()

	dir := t.TempDir()
	src, err := Fetch(context.Background(), dcl.NewClient(srv.URL), []string{cdSKID}, dir, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if src.Ledger != srv.URL || !src.BuiltAt.Equal(testNow) || src.PAA.ExpectedCount != 1 || src.CDSigners.ExpectedCount != 1 {
		t.Fatalf("source %+v", src)
	}
	s, err := snapshot.LoadAt(os.DirFS(dir), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if paas, cds := s.Len(); paas != 1 || cds != 1 {
		t.Fatalf("loaded %d PAAs, %d CD signers", paas, cds)
	}
	if v, ok := s.Vendor(0x1234); !ok || v.VendorName != "Lamps Inc" || v.CompanyLegalName != "Lamps Incorporated" {
		t.Fatalf("vendor 0x1234: %+v (%v)", v, ok)
	}
	if seed := s.VendorSeed(); seed == nil || seed.ExpectedCount != 1 || len(seed.Vendors) != 1 {
		t.Fatalf("vendor seed %+v", seed)
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"approvedRootCertificates":{"schemaVersion":0,"certs":[]}}`))
	}))
	defer empty.Close()
	if _, err := Fetch(context.Background(), dcl.NewClient(empty.URL), nil, dir, testNow); err == nil {
		t.Fatal("a ledger without roots wrote a snapshot")
	}
}

// TestEmbeddedHoldsCDSignerKeyIDs: the committed snapshot holds exactly
// the official CD signers Fetch is asked for.
func TestEmbeddedHoldsCDSignerKeyIDs(t *testing.T) {
	t.Parallel()
	s, err := snapshot.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if _, cds := s.Len(); cds != len(CDSignerKeyIDs) {
		t.Fatalf("%d CD signers, want %d", cds, len(CDSignerKeyIDs))
	}
	for _, id := range CDSignerKeyIDs {
		skid, _ := hex.DecodeString(id)
		if _, ok := s.CDSigner(context.Background(), skid); !ok {
			t.Errorf("CD signer %s missing", id)
		}
	}
}
