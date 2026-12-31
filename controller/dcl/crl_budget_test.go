// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/attestcert"
	"thingfabric.dev/go-fabric/internal/revocation"
)

// derSequenceOf is a SEQUENCE with a four-byte length around content.
func derSequenceOf(content []byte) []byte {
	n := len(content)
	return append([]byte{0x30, 0x84, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}, content...)
}

// TestDERNodeBudgetBoundsTheWalk: a body of maxCRLSize made of two-byte
// elements (one derNode per two bytes, the densest DER there is) is
// refused as malformed, and refusing it does not allocate in proportion
// to the nodes it names — the walk counts a constructed node's elements
// before it allocates them. A CRL of real entries (serial, revocation
// date, a reason-code extension) filling maxCRLSize still decodes.
func TestDERNodeBudgetBoundsTheWalk(t *testing.T) {
	hostile := derSequenceOf(bytes.Repeat([]byte{0x05, 0x00}, (maxCRLSize-6)/2))
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := readCRL(hostile, nil)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("a body of two-byte elements decoded; want it refused")
	}
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 1<<20 {
		t.Fatalf("refusing %d bytes allocated %d bytes; want at most 1 MiB", len(hostile), delta)
	}

	entry := []byte{
		0x30, 0x20, // revoked certificate
		0x02, 0x01, 0x01, // serial
		0x17, 0x0d, '2', '6', '0', '1', '0', '1', '0', '0', '0', '0', '0', '0', 'Z', // revocationDate
		0x30, 0x0c, 0x30, 0x0a, 0x06, 0x03, 0x55, 0x1d, 0x15, 0x04, 0x03, 0x0a, 0x01, 0x01, // reasonCode
	}
	genuine := derSequenceOf(bytes.Repeat(entry, (maxCRLSize-6)/len(entry)))
	n, err := derDecode(genuine)
	if err != nil {
		t.Fatalf("a %d-byte list of real entries: %v", len(genuine), err)
	}
	if want := (maxCRLSize - 6) / len(entry); len(n.Elements) != want {
		t.Fatalf("decoded %d entries, want %d", len(n.Elements), want)
	}
}

// readCRL is parseCRL and, on what it gave, readEntries.
func readCRL(crlDER, authorityName []byte) (crlParseResult, error) {
	r, err := parseCRL(crlDER)
	if err != nil {
		return r, err
	}
	err = r.readEntries(context.Background(), authorityName, revocation.SameName)
	return r, err
}

// TestCRLIssuerNamesComparedOncePerNamedIssuer: the entries that follow a
// certificateIssuer take the verdict on that name; none of them compares it
// again, however many there are.
func TestCRLIssuerNamesComparedOncePerNamedIssuer(t *testing.T) {
	t.Parallel()
	paa := dclCrlIssue(t, "Test PAA", dclCrlIssueOptions{ca: true})
	const entries = 2000
	serials, perEntry := make([]string, entries), make([][][]byte, entries)
	for i := range serials {
		serials[i] = fmt.Sprintf("01%04X", i)
	}
	perEntry[0] = [][]byte{dclCrlCertificateIssuer("Someone else", true, 1)}
	perEntry[entries/2] = [][]byte{dclCrlCertificateIssuer(paa.name, true, 1)}
	r, err := parseCRL(dclCrlBy(t, paa.crlSigner(), dclCrlOptions{perEntry: perEntry}, serials...))
	if err != nil {
		t.Fatal(err)
	}
	compared := 0
	if err := r.readEntries(t.Context(), paa.crlSigner().subjectDER, func(a, b []byte) bool {
		compared++
		return revocation.SameName(a, b)
	}); err != nil {
		t.Fatal(err)
	}
	if compared != 2 {
		t.Errorf("%d comparisons of issuer names, want 2, one per named issuer", compared)
	}
	if len(r.serials) != entries/2 {
		t.Errorf("%d serials, want the %d that follow the authority's name", len(r.serials), entries/2)
	}
}

// TestCRLEntriesReadAfterTheSignature: of a CRL whose signature does not
// verify no entry is read, so what its entries hold is never the reason of the
// refusal; with a good signature it is.
func TestCRLEntriesReadAfterTheSignature(t *testing.T) {
	t.Parallel()
	paa := dclCrlIssue(t, "Test PAA", dclCrlIssueOptions{ca: true})
	signer, err := attestcert.Parse(paa.der, attestcert.KindPAA, false)
	if err != nil {
		t.Fatal(err)
	}
	auth := crlAuthority{signer: signer, name: signer.X509.RawSubject}
	opts := dclCrlOptions{entryExtensions: [][]byte{dclCrlCertificateIssuer(paa.name, false, 1)}}
	forger := paa.crlSigner()
	if forger.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		by   dclCrlSigner
		want string
	}{{"another key", forger, "signature"}, {"the signer's key", paa.crlSigner(), "unsupported critical extension"}} {
		_, err := authenticateCRL(t.Context(), dcl.RevocationPoint{}, dclCrlBy(t, tc.by, opts), auth, false)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !isRejected(err) {
			t.Errorf("signed with %s: %v, want a rejection that names %q", tc.name, err, tc.want)
		}
	}
}

// TestCRLReadingEndsWithItsContext: neither the CRL nor its entries are read on
// for a lookup that has ended, and that is no rejection of the CRL.
func TestCRLReadingEndsWithItsContext(t *testing.T) {
	t.Parallel()
	paa := dclCrlIssue(t, "Test PAA", dclCrlIssueOptions{ca: true})
	crl := dclCrlBy(t, paa.crlSigner(), dclCrlOptions{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r, err := parseCRL(crl)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.readEntries(ctx, nil, revocation.SameName); !errors.Is(err, context.Canceled) || len(r.serials) != 0 {
		t.Errorf("readEntries: %v with %d serials, want the context's error and none", err, len(r.serials))
	}
	if _, err := authenticateCRL(ctx, dcl.RevocationPoint{}, crl, crlAuthority{}, false); !errors.Is(err, context.Canceled) || isRejected(err) {
		t.Errorf("authenticateCRL: %v, want the context's error", err)
	}
}
