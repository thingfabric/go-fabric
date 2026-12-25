// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package mattercert_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/secure/mattercert"
)

// nocChain builds root → ICAC → NOC with the given tweaks applied to the
// ICAC and NOC option sets, and returns the verifier plus the two leaf
// certificates.
func nocChain(t *testing.T, tweakICAC, tweakNOC func(*verifyTestCertOpts)) (v *mattercert.Verifier, noc, icac []byte) {
	t.Helper()
	rootPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	icacPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	nocPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	now := nowEpoch()

	rootRaw := buildSignedCert(t, verifyTestCertOpts{
		notBefore: now - 100, issuerRCACID: 0x0001,
		subjectHasRCACID: true, subjectRCACID: 0x0001, pubKey: marshalPub(rootPriv),
	}, rootPriv)
	rootCert, err := mattercert.Decode(rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	icacOpts := verifyTestCertOpts{
		notBefore: now - 100, issuerRCACID: 0x0001,
		subjectHasICACID: true, subjectICACID: 0x0002,
		subjectHasFabricID: true, subjectFabricID: 0xBBBB,
		pubKey: marshalPub(icacPriv),
	}
	if tweakICAC != nil {
		tweakICAC(&icacOpts)
	}
	nocOpts := verifyTestCertOpts{
		notBefore: now - 100, issuerRCACID: 0x0001, issuerHasICACID: true, issuerICACID: 0x0002,
		subjectHasNodeID: true, subjectNodeID: 0xAAAA,
		subjectHasFabricID: true, subjectFabricID: 0xBBBB,
		pubKey: marshalPub(nocPriv),
	}
	if tweakNOC != nil {
		tweakNOC(&nocOpts)
	}
	v, err = mattercert.NewVerifier(rootCert.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return v, buildSignedCert(t, nocOpts, icacPriv), buildSignedCert(t, icacOpts, rootPriv)
}

// TestVerify_StructuralPredicates pins the predicates a
// cryptographically valid chain must still satisfy — the ones matter.js
// Noc.ts / Icac.ts enforce. The fabric id case (the second row, after
// the control) is the one with teeth:
// without it an ICAC issued for fabric A signing a NOC for fabric B
// under the same root would open a session on B.
func TestVerify_StructuralPredicates(t *testing.T) {
	t.Parallel()
	bTrue, bFalse := true, false
	ku := func(v uint16) *uint16 { return &v }
	cases := []struct {
		name      string
		icac, noc func(*verifyTestCertOpts)
		wantErr   error
	}{
		{"well-formed chain verifies", nil, nil, nil},
		{"ICAC fabric id differs from NOC fabric id", func(o *verifyTestCertOpts) { o.subjectFabricID = 0xCCCC }, nil, mattercert.ErrChainBroken},
		{"ICAC without fabric id is allowed", func(o *verifyTestCertOpts) { o.subjectHasFabricID = false }, nil, nil},
		// The CA cases flip the CA bit alone: putTestExtensions derives
		// keyUsage and the EKU from it, and a coupled change lets the
		// keyUsage check refuse first.
		{"NOC flagged as CA", nil, func(o *verifyTestCertOpts) { o.extIsCA, o.extKeyUsage, o.extEKU = &bTrue, ku(0x0001), []uint8{1, 2} }, mattercert.ErrMalformed},
		{"NOC without digitalSignature keyUsage", nil, func(o *verifyTestCertOpts) { o.extKeyUsage = ku(0x0060) }, mattercert.ErrMalformed},
		{"NOC without serverAuth/clientAuth EKU", nil, func(o *verifyTestCertOpts) { o.extEKU = []uint8{3} }, mattercert.ErrMalformed},
		// Pin db021da0: Noc.ts:148-156 (extendedKeyUsage, KEY_PURPOSE_SERVER_AUTH)
		// requires serverAuth (CHIP's rule); clientAuth alone does not pass.
		{"NOC with clientAuth only", nil, func(o *verifyTestCertOpts) { o.extEKU = []uint8{2} }, mattercert.ErrMalformed},
		{"NOC with serverAuth only is allowed", nil, func(o *verifyTestCertOpts) { o.extEKU = []uint8{1} }, nil},
		{"NOC with serverAuth and further key purposes is allowed", nil, func(o *verifyTestCertOpts) { o.extEKU = []uint8{1, 2, 3} }, nil},
		// Pin db021da0: the DN limits — no matter-vvs-id in a NOC or ICAC (vvsId,
		// Noc.ts:109-112; vvsId, Icac.ts:93-96), at most five RDNs (MAX_RDNS,
		// OperationalBase.ts:92-97). A single-valued field given twice (repeated,
		// DistinguishedName.ts:261-283) has no case in this table.
		{"NOC carrying a matter-vvs-id", nil, func(o *verifyTestCertOpts) { v := uint64(7); o.subjectVVSID = &v }, mattercert.ErrMalformed},
		{"ICAC carrying a matter-vvs-id", func(o *verifyTestCertOpts) { v := uint64(7); o.subjectVVSID = &v }, nil, mattercert.ErrMalformed},
		{"NOC subject with six RDNs", nil, func(o *verifyTestCertOpts) { o.subjectExtraRDNs = 4 }, mattercert.ErrMalformed},
		{"NOC subject with five RDNs is allowed", nil, func(o *verifyTestCertOpts) { o.subjectExtraRDNs = 3 }, nil},
		{"NOC fabric id 0", nil, func(o *verifyTestCertOpts) { o.subjectFabricID = 0 }, mattercert.ErrMalformed},
		{"NOC node id outside the operational range", nil, func(o *verifyTestCertOpts) { o.subjectNodeID = 0xFFFF_FFF0_0000_0001 }, mattercert.ErrMalformed},
		{"NOC carrying an ICAC id in its subject", nil, func(o *verifyTestCertOpts) { o.subjectHasICACID, o.subjectICACID = true, 0x0002 }, mattercert.ErrMalformed},
		{"ICAC not a CA", func(o *verifyTestCertOpts) { o.extIsCA, o.extKeyUsage, o.extEKU = &bFalse, ku(0x0060), []uint8{} }, nil, mattercert.ErrMalformed},
		{"ICAC keyUsage without keyCertSign", func(o *verifyTestCertOpts) { o.extKeyUsage = ku(0x0001) }, nil, mattercert.ErrMalformed},
		{"ICAC with digitalSignature added is allowed", func(o *verifyTestCertOpts) { o.extKeyUsage = ku(0x0061) }, nil, nil},
		{"ICAC carrying an EKU", func(o *verifyTestCertOpts) { o.extEKU = []uint8{1} }, nil, mattercert.ErrMalformed},
		{"NOC without extensions at all", nil, func(o *verifyTestCertOpts) { o.noExtensions = true }, mattercert.ErrMalformed},
		{"NOC with three CATs is allowed", nil, func(o *verifyTestCertOpts) { o.subjectCATs = []uint32{0x00010001, 0x00020001, 0x00030002} }, nil},
		{"NOC with four CATs", nil, func(o *verifyTestCertOpts) { o.subjectCATs = []uint32{0x00010001, 0x00020001, 0x00030001, 0x00040001} }, mattercert.ErrMalformed},
		{"NOC CAT with version 0", nil, func(o *verifyTestCertOpts) { o.subjectCATs = []uint32{0x00010000} }, mattercert.ErrMalformed},
		{"NOC CAT identifier repeated", nil, func(o *verifyTestCertOpts) { o.subjectCATs = []uint32{0x00010001, 0x00010002} }, mattercert.ErrMalformed},
		{"NOC subjectKeyIdentifier not 160 bit", nil, func(o *verifyTestCertOpts) { o.extSKID = []byte{1, 2, 3} }, mattercert.ErrMalformed},
		{"ICAC carrying an RCAC id", func(o *verifyTestCertOpts) { o.subjectHasRCACID, o.subjectRCACID = true, 0x0001 }, nil, mattercert.ErrMalformed},
		{"ICAC carrying CATs", func(o *verifyTestCertOpts) { o.subjectCATs = []uint32{0x00010001} }, nil, mattercert.ErrMalformed},
		{"ICAC fabric id 0", func(o *verifyTestCertOpts) { o.subjectFabricID = 0 }, nil, mattercert.ErrMalformed},
		{"ICAC subjectKeyIdentifier not 160 bit", func(o *verifyTestCertOpts) { o.extSKID = []byte{9} }, nil, mattercert.ErrMalformed},
		{"NOC with a nested CAT-free chain and an oversized ICAC", func(o *verifyTestCertOpts) { o.extSKID = bytes.Repeat([]byte{0xAA}, 20) }, func(o *verifyTestCertOpts) { o.extAKID = bytes.Repeat([]byte{0xAA}, 20) }, nil},
		// The authority key identifier — Noc.ts:167-188 (authorityKeyIdentifier),
		// Icac.ts:147-159 (authorityKeyIdentifier).
		{"NOC without authorityKeyIdentifier", nil, func(o *verifyTestCertOpts) { o.noAKID = true }, mattercert.ErrMalformed},
		{"NOC authorityKeyIdentifier not 160 bit", nil, func(o *verifyTestCertOpts) { o.extAKID = []byte{1, 2} }, mattercert.ErrMalformed},
		{"NOC authorityKeyIdentifier names neither root nor ICAC", func(o *verifyTestCertOpts) { o.extSKID = bytes.Repeat([]byte{0xAA}, 20) }, func(o *verifyTestCertOpts) { o.extAKID = bytes.Repeat([]byte{0xBB}, 20) }, mattercert.ErrChainBroken},
		{"ICAC without authorityKeyIdentifier", func(o *verifyTestCertOpts) { o.noAKID = true }, nil, mattercert.ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, noc, icac := nocChain(t, tc.icac, tc.noc)
			_, err := v.Verify(noc, icac)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestVerify_CapsTLVSize — §6.1.3 caps an operational
// certificate at 400 TLV bytes (matter.js MAX_TLV_BYTES,
// OperationalBase.ts:22-23); Verify refuses a longer one.
func TestVerify_CapsTLVSize(t *testing.T) {
	t.Parallel()
	v, noc, icac := nocChain(t, nil, nil)
	big := append(append([]byte(nil), noc...), make([]byte, mattercert.MaxOperationalCertTLVBytes)...)
	if _, err := v.Verify(big, icac); !errors.Is(err, mattercert.ErrMalformed) {
		t.Fatalf("a %d-byte NOC was not refused: %v", len(big), err)
	}
}

// TestVerify_ShapePredicateThatFires holds three NOC / ICAC shape
// predicates on their own ("NOC must not be a CA", "ICAC must be a CA",
// "cert is not an ICAC"): every case changes one property of an
// otherwise valid chain and names the predicate that must refuse it, so a
// case cannot pass on a neighbouring check that rejects with the same
// sentinel. The ICAC position is IsICA's — an ICAC id and no node id
// (decode.go IsICA) — which checkICACShape does not repeat.
func TestVerify_ShapePredicateThatFires(t *testing.T) {
	t.Parallel()
	bTrue, bFalse := true, false
	ku := func(v uint16) *uint16 { return &v }
	// asICAC keeps the CA extensions of an ICAC whatever the subject says:
	// putTestExtensions reads "no node id" as "CA".
	asICAC := func(o *verifyTestCertOpts) { o.extIsCA, o.extKeyUsage, o.extEKU = &bTrue, ku(0x0060), []uint8{} }
	cases := []struct {
		name      string
		icac, noc func(*verifyTestCertOpts)
		wantErr   error
		wantMsg   string
	}{
		{"NOC with the CA bit set", nil, func(o *verifyTestCertOpts) { o.extIsCA, o.extKeyUsage, o.extEKU = &bTrue, ku(0x0001), []uint8{1, 2} }, mattercert.ErrMalformed, "NOC must not be a CA"},
		{"ICAC with the CA bit clear", func(o *verifyTestCertOpts) { o.extIsCA, o.extKeyUsage, o.extEKU = &bFalse, ku(0x0060), []uint8{} }, nil, mattercert.ErrMalformed, "ICAC must be a CA"},
		{"ICAC position holding a certificate with a node id", func(o *verifyTestCertOpts) {
			asICAC(o)
			o.subjectHasNodeID, o.subjectNodeID = true, 0xCCCC
		}, nil, mattercert.ErrMalformed, "cert is not an ICAC"},
		// Without IsICA the NOC's issuer ICAC-ID check still refuses this
		// one (ChainBroken); the node-id case above has no second guard.
		{"ICAC position holding a certificate without an ICAC id", func(o *verifyTestCertOpts) {
			asICAC(o)
			o.subjectHasICACID = false
		}, nil, mattercert.ErrMalformed, "cert is not an ICAC"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, noc, icac := nocChain(t, tc.icac, tc.noc)
			_, err := v.Verify(noc, icac)
			if !errors.Is(err, tc.wantErr) || !strings.Contains(fmt.Sprint(err), tc.wantMsg) {
				t.Fatalf("err = %v, want %v from the predicate %q", err, tc.wantErr, tc.wantMsg)
			}
		})
	}
}

// TestVerifyRefusesANOCWhoseIssuerNamesNoCA: a NOC whose issuer has neither a
// matter-icac-id nor a matter-rcac-id is refused, behind an ICAC of id 0,
// which a missing id reads as, and straight under the root.
func TestVerifyRefusesANOCWhoseIssuerNamesNoCA(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		direct, named bool
	}{
		"under an ICAC of id 0":              {direct: false},
		"under the root":                     {direct: true},
		"under an ICAC of id 0, which named": {direct: false, named: true},
		"under the root, which named":        {direct: true, named: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := nowEpoch()
			rootPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			caPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			nocPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			icac := buildSignedCert(t, verifyTestCertOpts{
				notBefore: now - 100, issuerRCACID: 1, subjectHasICACID: true, subjectICACID: 0, pubKey: marshalPub(caPriv),
			}, rootPriv)
			opts := verifyTestCertOpts{
				notBefore: now - 100, issuerNoRCACID: true, issuerRCACID: 1,
				subjectHasNodeID: true, subjectNodeID: 0xAAAA, subjectHasFabricID: true, subjectFabricID: 0xBBBB,
				pubKey: marshalPub(nocPriv),
			}
			signer := caPriv
			if tc.direct {
				icac, signer = nil, rootPriv
				opts.issuerNoRCACID = !tc.named
			} else {
				opts.issuerHasICACID = tc.named
			}
			v, err := mattercert.NewVerifier(marshalPub(rootPriv))
			if err != nil {
				t.Fatal(err)
			}
			_, err = v.Verify(buildSignedCert(t, opts, signer), icac)
			if tc.named && err != nil || !tc.named && !errors.Is(err, mattercert.ErrMalformed) {
				t.Errorf("Verify = %v, the issuer names its CA: %t", err, tc.named)
			}
		})
	}
}
