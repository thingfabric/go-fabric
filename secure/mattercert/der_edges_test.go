// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2023 Project CHIP Authors, Copyright 2019 Google LLC, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package mattercert

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// derRaw marshals one DER value from its class, tag and content.
func derRaw(t *testing.T, class, tag int, compound bool, content []byte) []byte {
	t.Helper()
	b, err := asn1.Marshal(asn1.RawValue{Class: class, Tag: tag, IsCompound: compound, Bytes: content})
	if err != nil {
		t.Fatalf("asn1.Marshal: %v", err)
	}
	return b
}

func derSeq(t *testing.T, children ...[]byte) []byte {
	t.Helper()
	return derRaw(t, asn1.ClassUniversal, asn1.TagSequence, true, bytes.Join(children, nil))
}

func derSet(t *testing.T, children ...[]byte) []byte {
	t.Helper()
	return derRaw(t, asn1.ClassUniversal, asn1.TagSet, true, bytes.Join(children, nil))
}

func derMust(t *testing.T, v any) []byte {
	t.Helper()
	b, err := asn1.Marshal(v)
	if err != nil {
		t.Fatalf("asn1.Marshal(%T): %v", v, err)
	}
	return b
}

func derChildrenOf(t *testing.T, full []byte) [][]byte {
	t.Helper()
	var v asn1.RawValue
	if _, err := asn1.Unmarshal(full, &v); err != nil {
		t.Fatalf("asn1.Unmarshal: %v", err)
	}
	parts, err := derChildren(v.Bytes)
	if err != nil {
		t.Fatalf("derChildren: %v", err)
	}
	out := make([][]byte, len(parts))
	for i, p := range parts {
		out[i] = p.FullBytes
	}
	return out
}

// derParts is a DER certificate split into its TBS fields (the version
// [0] included when present), its algorithm and its signature, so one
// field can be replaced and the certificate reassembled.
type derParts struct {
	fields   [][]byte
	alg, sig []byte
}

func derPartsOf(t *testing.T, der []byte) derParts {
	t.Helper()
	top := derChildrenOf(t, der)
	if len(top) != 3 {
		t.Fatalf("certificate of %d root elements", len(top))
	}
	return derParts{fields: derChildrenOf(t, top[0]), alg: top[1], sig: top[2]}
}

// idx is the index of the n-th TBS field after the version: 0 serial,
// 1 algorithm, 2 issuer, 3 validity, 4 subject, 5 public key, 6 extensions.
func (p derParts) idx(n int) int {
	if p.fields[0][0] == 0xa0 {
		return n + 1
	}
	return n
}

func (p derParts) with(n int, field []byte) derParts {
	p.fields = slices.Clone(p.fields)
	p.fields[p.idx(n)] = field
	return p
}

func (p derParts) tbs(t *testing.T) []byte { t.Helper(); return derSeq(t, p.fields...) }

func (p derParts) cert(t *testing.T) []byte { t.Helper(); return derSeq(t, p.tbs(t), p.alg, p.sig) }

func (p derParts) certWithAlg(t *testing.T, alg []byte) []byte {
	t.Helper()
	return derSeq(t, p.with(1, alg).tbs(t), alg, p.sig)
}

func derCtx3(t *testing.T, children ...[]byte) []byte {
	t.Helper()
	return derRaw(t, asn1.ClassContextSpecific, 3, true, bytes.Join(children, nil))
}

func derExt(t *testing.T, oid asn1.ObjectIdentifier, value []byte) []byte {
	t.Helper()
	return derSeq(t, derMust(t, oid), derRaw(t, asn1.ClassUniversal, asn1.TagOctetString, false, value))
}

func derUTC(t *testing.T, s string) []byte {
	t.Helper()
	return derRaw(t, asn1.ClassUniversal, asn1.TagUTCTime, false, []byte(s))
}

// extensionsByOID maps the certificate's extension entries by their OID.
func (p derParts) extensionsByOID(t *testing.T) map[string][]byte {
	t.Helper()
	seqs := derChildrenOf(t, p.fields[p.idx(6)])
	if len(seqs) != 1 {
		t.Fatalf("extensions of %d sequences", len(seqs))
	}
	out := map[string][]byte{}
	for _, e := range derChildrenOf(t, seqs[0]) {
		var oid asn1.ObjectIdentifier
		if _, err := asn1.Unmarshal(derChildrenOf(t, e)[0], &oid); err != nil {
			t.Fatalf("extension OID: %v", err)
		}
		out[oid.String()] = e
	}
	return out
}

// Every malformed part of a DER certificate is refused as ErrMalformed
// (or ErrUnsupportedAlgorithm for an algorithm this module does not
// speak) — parseAsn1Certificate (Certificate.ts:645-815 at 2fc8945be)
// throws on the malformed structures (the root :659-663, the
// TBSCertificate :670-672, the version :678-682, the signature algorithm
// :691-698, the validity :711-713, the public key :723-731 and :747-753,
// the extensions :765-767 and parseExtensions :446-447, :488-489,
// :591-592); a signature algorithm or a curve it does not know it reads as
// 0 (:703, :755-756), which this module refuses.
func TestDecodeDERRefusesEachMalformedPart(t *testing.T) {
	t.Parallel()
	rcac := certificatesExternalDER(t, "RCAC")
	p := derPartsOf(t, rcac)
	if !bytes.Equal(p.cert(t), rcac) {
		t.Fatal("the reassembled RCAC differs from the original")
	}
	spki := derChildrenOf(t, p.fields[p.idx(5)])
	badOID := derRaw(t, asn1.ClassUniversal, asn1.TagOID, false, []byte{0x80})
	garbageSeq := derRaw(t, asn1.ClassUniversal, asn1.TagSequence, true, []byte{0xff})
	sha384 := derSeq(t, derMust(t, asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 3}))
	validity := func(a, b string) []byte { return derSeq(t, derUTC(t, a), derUTC(t, b)) }
	keyAlg := func(key, curve []byte) []byte { return derSeq(t, derSeq(t, key, curve), spki[1]) }
	unknownPurpose := derMust(t, []asn1.ObjectIdentifier{{1, 3, 6, 1, 5, 5, 7, 3, 17}})
	exts := func(entries ...[]byte) []byte { return derCtx3(t, derSeq(t, entries...)) }
	criticalExt := func(oid asn1.ObjectIdentifier, flag ...byte) []byte {
		return derSeq(t, derMust(t, oid), derRaw(t, asn1.ClassUniversal, asn1.TagBoolean, false, flag), derRaw(t, asn1.ClassUniversal, asn1.TagOctetString, false, []byte{0x03, 0x02, 0x01, 0x06}))
	}
	one, wide := big.NewInt(1), new(big.Int).Lsh(big.NewInt(1), 256)
	if p.fields[0][0] != 0xa0 {
		t.Fatal("the RCAC carries no version field")
	}
	withVersion := func(content []byte) []byte {
		q := p
		q.fields = slices.Clone(p.fields)
		q.fields[0] = derRaw(t, asn1.ClassContextSpecific, 0, true, content)
		return q.cert(t)
	}

	cases := []struct {
		name string
		der  []byte
		want string
		is   error
	}{
		{"trailing byte", append(slices.Clone(rcac), 0), "not a DER certificate", ErrMalformed},
		// The version [0] holds an INTEGER with content (matter.js
		// Certificate.ts:676-684, derUnsignedInteger :399-406 at 2fc8945be).
		{"version not an INTEGER", withVersion(derRaw(t, asn1.ClassUniversal, asn1.TagOctetString, false, []byte{2})), "invalid certificate version structure", ErrMalformed},
		{"version empty", withVersion(nil), "invalid certificate version structure", ErrMalformed},
		{"version an INTEGER without content", withVersion([]byte{0x02, 0x00}), "INTEGER without content", ErrMalformed},
		{"not a sequence", derRaw(t, asn1.ClassUniversal, asn1.TagOctetString, false, []byte{1}), "not a DER certificate", ErrMalformed},
		{"two root elements", derSeq(t, p.tbs(t), p.alg), "expected 3 root elements", ErrMalformed},
		{"five TBS fields", derSeq(t, derSeq(t, p.fields[:5]...), p.alg, p.sig), "invalid TBSCertificate structure", ErrMalformed},
		{"TBS content unreadable", derSeq(t, garbageSeq, p.alg, p.sig), "invalid TBSCertificate structure", ErrMalformed},
		{"algorithm differs inside and outside", derSeq(t, p.tbs(t), sha384, p.sig), "two signature algorithms", ErrMalformed},
		{"unsupported algorithm", p.certWithAlg(t, sha384), "signature algorithm", ErrUnsupportedAlgorithm},
		{"algorithm without an OID", p.certWithAlg(t, derSeq(t, derMust(t, 1))), "invalid signature algorithm structure", ErrMalformed},
		{"algorithm OID unreadable", p.certWithAlg(t, derSeq(t, badOID)), "invalid signature algorithm structure", ErrMalformed},
		{"issuer unreadable", p.with(2, garbageSeq).cert(t), "issuer: ", ErrMalformed},
		{"validity of three", p.with(3, derSeq(t, derUTC(t, "260101000000Z"), derUTC(t, "270101000000Z"), derUTC(t, "280101000000Z"))).cert(t), "invalid validity structure", ErrMalformed},
		{"notBefore unreadable", p.with(3, validity("garbage", "270101000000Z")).cert(t), "unsupported date", ErrMalformed},
		{"notBefore without seconds", p.with(3, validity("2601010000Z", "270101000000Z")).cert(t), "unsupported date", ErrMalformed},
		{"notAfter with a zone offset", p.with(3, validity("260101000000Z", "270101000000+0100")).cert(t), "unsupported date", ErrMalformed},
		{"notBefore before the Matter epoch", p.with(3, validity("700101000000Z", "270101000000Z")).cert(t), "before the Matter epoch", ErrMalformed},
		{"subject unreadable", p.with(4, garbageSeq).cert(t), "subject: ", ErrMalformed},
		{"public key of one element", p.with(5, derSeq(t, spki[0])).cert(t), "invalid public key structure", ErrMalformed},
		{"public key algorithm of one element", p.with(5, derSeq(t, derSeq(t, derMust(t, oidEcPublicKey)), spki[1])).cert(t), "invalid public key algorithm structure", ErrMalformed},
		{"public key algorithm OID unreadable", p.with(5, keyAlg(badOID, derMust(t, oidPrime256v1))).cert(t), "public key algorithm: ", ErrMalformed},
		{"public key curve OID unreadable", p.with(5, keyAlg(derMust(t, oidEcPublicKey), badOID)).cert(t), "public key curve: ", ErrMalformed},
		{"public key on another curve", p.with(5, keyAlg(derMust(t, oidEcPublicKey), derMust(t, asn1.ObjectIdentifier{1, 3, 132, 0, 34}))).cert(t), "public key", ErrUnsupportedAlgorithm},
		{"public key with unused bits", p.with(5, derSeq(t, spki[0], derMust(t, asn1.BitString{Bytes: []byte{1, 2, 3}, BitLength: 23}))).cert(t), "has unused bits", ErrMalformed},
		{"extensions field absent", p.with(6, derSeq(t)).cert(t), "a mandatory extension is missing", ErrMalformed},
		{"extensions of two sequences", p.with(6, derCtx3(t, derSeq(t), derSeq(t))).cert(t), "invalid extensions structure", ErrMalformed},
		{"extensions list unreadable", p.with(6, derCtx3(t, garbageSeq)).cert(t), "invalid extensions structure", ErrMalformed},
		{"basic constraints unreadable", p.with(6, exts(derExt(t, kindOf(extTagBasicConstraints).oid, []byte{0xff}))).cert(t), "basic-constraints: ", ErrMalformed},
		{"key usage unreadable", p.with(6, exts(derExt(t, kindOf(extTagKeyUsage).oid, []byte{0xff}))).cert(t), "key-usage: ", ErrMalformed},
		{"extended key usage unreadable", p.with(6, exts(derExt(t, kindOf(extTagExtendedKeyUsage).oid, []byte{0xff}))).cert(t), "extended-key-usage: ", ErrMalformed},
		{"subject key id unreadable", p.with(6, exts(derExt(t, kindOf(extTagSubjectKeyID).oid, []byte{0xff}))).cert(t), "subject-key-id: ", ErrMalformed},
		{"authority key id unreadable", p.with(6, exts(derExt(t, kindOf(extTagAuthorityKeyID).oid, []byte{0xff}))).cert(t), "authority-key-id: ", ErrMalformed},
		// The critical flag of any extension holds one content byte
		// (Certificate.ts:391-397, :460-463 at 2fc8945be).
		{"critical flag without content", p.with(6, exts(criticalExt(kindOf(extTagKeyUsage).oid))).cert(t), "critical flag", ErrMalformed},
		{"critical flag of two bytes", p.with(6, exts(criticalExt(kindOf(extTagKeyUsage).oid, 0xff, 0xff))).cert(t), "critical flag", ErrMalformed},
		{"critical flag of two bytes on an extension not read", p.with(6, exts(append([][]byte{criticalExt(asn1.ObjectIdentifier{2, 5, 29, 99}, 0xff, 0xff)}, slices.Collect(maps.Values(p.extensionsByOID(t)))...)...)).cert(t), "critical flag", ErrMalformed},
		{"an extension twice", p.with(6, exts(append(slices.Collect(maps.Values(p.extensionsByOID(t))), derExt(t, kindOf(extTagKeyUsage).oid, derMust(t, asn1.BitString{})))...)).cert(t), "extension 2 repeated", ErrMalformed},
		{"an extended key usage twice, the first without a purpose Matter knows", p.with(6, exts(append(slices.Collect(maps.Values(p.extensionsByOID(t))),
			derExt(t, kindOf(extTagExtendedKeyUsage).oid, unknownPurpose), derExt(t, kindOf(extTagExtendedKeyUsage).oid, unknownPurpose))...)).cert(t), "extension 3 repeated", ErrMalformed},
		{"an authority key id twice, the first without a key", p.with(6, exts(append([][]byte{derExt(t, kindOf(extTagAuthorityKeyID).oid, derSeq(t))},
			slices.Collect(maps.Values(p.extensionsByOID(t)))...)...)).cert(t), "extension 5 repeated", ErrMalformed},
		{"a required extension missing", p.with(6, exts(p.extensionsByOID(t)[kindOf(extTagBasicConstraints).oid.String()])).cert(t), "a mandatory extension is missing", ErrMalformed},
		{"signature not a bit string", derSeq(t, p.tbs(t), p.alg, derRaw(t, asn1.ClassUniversal, asn1.TagOctetString, false, []byte{1})), "signature: ", ErrMalformed},
		{"signature not an ECDSA-Sig-Value", derSeq(t, p.tbs(t), p.alg, derMust(t, asn1.BitString{Bytes: []byte{0xff}, BitLength: 8})), "not an ECDSA-Sig-Value", ErrMalformed},
		// r or s wider than 32 bytes: a certificate arrives before it is
		// trusted, so this is an error and never a panic.
		{"signature r wider than 32 bytes", derSeq(t, p.tbs(t), p.alg, derSigValue(t, wide, one)), "longer than 32 bytes", ErrMalformed},
		{"signature s wider than 32 bytes", derSeq(t, p.tbs(t), p.alg, derSigValue(t, one, wide)), "longer than 32 bytes", ErrMalformed},
		{"signature r of 300 bits", derSeq(t, p.tbs(t), p.alg, derSigValue(t, new(big.Int).Lsh(big.NewInt(1), 300), one)), "longer than 32 bytes", ErrMalformed},
		// Values the TLV form cannot carry: pathLen is a TlvUInt8, the
		// validity times TlvUInt32 (operational.ts:42, :138-139 at
		// 2fc8945be).
		{"pathLen 256", p.with(6, exts(derExt(t, kindOf(extTagBasicConstraints).oid, derSeq(t, derMust(t, true), derMust(t, 256))))).cert(t), "pathLenConstraint 256", ErrMalformed},
		{"notAfter beyond 32 bits", p.with(3, derSeq(t, derUTC(t, "210101000000Z"), derRaw(t, asn1.ClassUniversal, asn1.TagGeneralizedTime, false, []byte("22000101000000Z")))).cert(t), "exceeds 32 bits", ErrMalformed},
		{"notBefore beyond 32 bits", p.with(3, derSeq(t, derRaw(t, asn1.ClassUniversal, asn1.TagGeneralizedTime, false, []byte("21370101000000Z")), derUTC(t, "301230000000Z"))).cert(t), "exceeds 32 bits", ErrMalformed},
		{"signature r not an INTEGER", derSeq(t, p.tbs(t), p.alg, derSigBits(t, derSeq(t, derRaw(t, asn1.ClassUniversal, asn1.TagOctetString, false, []byte{1}), derMust(t, one)))), "not an ECDSA-Sig-Value", ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := DecodeDER(tc.der)
			if err == nil || !errors.Is(err, tc.is) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("DecodeDER = %v, want %v containing %q", err, tc.is, tc.want)
			}
		})
	}
}

// derSigBits wraps a DER ECDSA-Sig-Value in the certificate's signature
// BIT STRING.
func derSigBits(t *testing.T, sigValue []byte) []byte {
	t.Helper()
	return derMust(t, asn1.BitString{Bytes: sigValue, BitLength: 8 * len(sigValue)})
}

// derSigValue is the signature BIT STRING of SEQUENCE { r, s }.
func derSigValue(t *testing.T, r, s *big.Int) []byte {
	t.Helper()
	return derSigBits(t, derMust(t, ecdsaSignature{R: r, S: s}))
}

// The signature's r and s are read as matter.js reads them: the
// INTEGER's content bytes, 32 of them, 33 with a leading zero, fewer
// padded to 32 (EcdsaSignature.ts:28-29, DerCodec.ts:338-353 at
// 2fc8945be) — so a negative INTEGER is its two's-complement bytes, not
// its magnitude.
func TestDecodeDERReadsSignatureIntegersAsTheirBytes(t *testing.T) {
	t.Parallel()
	p := derPartsOf(t, certificatesExternalDER(t, "RCAC"))
	max256 := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	pad := func(b ...byte) []byte { return append(make([]byte, 32-len(b)), b...) }
	cases := []struct {
		name string
		r, s *big.Int
		want []byte
	}{
		{"short values padded", big.NewInt(1), big.NewInt(0x0203), slices.Concat(pad(1), pad(2, 3))},
		{"33 bytes with a leading zero", max256, big.NewInt(0), slices.Concat(bytes.Repeat([]byte{0xff}, 32), pad(0))},
		{"negative as its bytes", big.NewInt(-5), big.NewInt(1), slices.Concat(pad(0xfb), pad(1))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, err := DecodeDER(derSeq(t, p.tbs(t), p.alg, derSigValue(t, tc.r, tc.s)))
			if err != nil {
				t.Fatalf("DecodeDER: %v", err)
			}
			if !bytes.Equal(c.Signature, tc.want) {
				t.Fatalf("Signature = %x, want %x", c.Signature, tc.want)
			}
		})
	}
}

// The basic-constraints pathLenConstraint is read as matter.js reads it:
// the INTEGER's content bytes as an unsigned number (derUnsignedInteger,
// Certificate.ts:400-406, called at :505-509 at 2fc8945be) — so a negative
// INTEGER is its two's-complement bytes, never "absent" — and a value
// that does not fit the TLV form's TlvUInt8 is refused.
func TestDecodeDERReadsPathLenAsItsBytes(t *testing.T) {
	t.Parallel()
	p := derPartsOf(t, certificatesExternalDER(t, "RCAC"))
	byOID := p.extensionsByOID(t)
	withBC := func(bc []byte) []byte {
		return p.with(6, derCtx3(t, derSeq(t,
			derExt(t, kindOf(extTagBasicConstraints).oid, bc), byOID[kindOf(extTagKeyUsage).oid.String()],
			byOID[kindOf(extTagSubjectKeyID).oid.String()], byOID[kindOf(extTagAuthorityKeyID).oid.String()],
		))).cert(t)
	}
	read := []struct {
		name    string
		bc      []byte
		has     bool
		pathLen uint8
	}{
		{"absent", derSeq(t, derMust(t, true)), false, 0},
		{"zero", derSeq(t, derMust(t, true), derMust(t, 0)), true, 0},
		{"255 with its leading zero", derSeq(t, derMust(t, true), derMust(t, 255)), true, 255},
		{"-1 as 0xff", derSeq(t, derMust(t, true), derMust(t, -1)), true, 255},
		{"-5 as 0xfb", derSeq(t, derMust(t, true), derMust(t, -5)), true, 251},
		{"without cA", derSeq(t, derMust(t, -5)), true, 251},
	}
	for _, tc := range read {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, err := DecodeDER(withBC(tc.bc))
			if err != nil {
				t.Fatalf("DecodeDER: %v", err)
			}
			if got, _ := c.Extensions.BasicConstraints(); got.HasPathLen != tc.has || got.PathLen != tc.pathLen {
				t.Fatalf("pathLen = %d (has %v), want %d (has %v)", got.PathLen, got.HasPathLen, tc.pathLen, tc.has)
			}
		})
	}
	refused := []struct {
		name string
		bc   []byte
		want string
	}{
		{"-129 as 0xff7f", derSeq(t, derMust(t, true), derMust(t, -129)), "pathLenConstraint 65407 exceeds 255"},
		{"an INTEGER without content", derSeq(t, derMust(t, true), derRaw(t, asn1.ClassUniversal, asn1.TagInteger, false, nil)), "pathLenConstraint is an INTEGER without content"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := DecodeDER(withBC(tc.bc)); !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("DecodeDER = %v, want ErrMalformed containing %q", err, tc.want)
			}
		})
	}
}

// A truncated certificate is refused at every length, never read past
// its end.
func TestDecodeDERRefusesEveryTruncation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"RCAC", "ICAC", "NOC"} {
		der := certificatesExternalDER(t, kind)
		for n := range der {
			if _, err := DecodeDER(der[:n]); err == nil {
				t.Fatalf("%s[:%d] decoded", kind, n)
			}
		}
	}
}

// Extension entries that are not Matter's are skipped whatever their
// shape — parseExtensions (Certificate.ts:431-587) reads the five by OID
// and leaves the rest — and every extended-key-usage purpose maps to its
// Matter id.
func TestDecodeDERSkipsForeignExtensionsAndReadsEveryKeyPurpose(t *testing.T) {
	t.Parallel()
	p := derPartsOf(t, certificatesExternalDER(t, "RCAC"))
	byOID := p.extensionsByOID(t)
	oneElement := derSeq(t, derMust(t, kindOf(extTagKeyUsage).oid))
	badOID := derSeq(t, derRaw(t, asn1.ClassUniversal, asn1.TagOID, false, []byte{0x80}), derRaw(t, asn1.ClassUniversal, asn1.TagOctetString, false, []byte{1}))
	altName := derExt(t, asn1.ObjectIdentifier{2, 5, 29, 17}, []byte{0x30, 0x00})
	eku := derExt(t, kindOf(extTagExtendedKeyUsage).oid, derMust(t, []asn1.ObjectIdentifier{
		{1, 3, 6, 1, 5, 5, 7, 3, 1},
		{1, 3, 6, 1, 5, 5, 7, 3, 2},
		{1, 3, 6, 1, 5, 5, 7, 3, 3},
		{1, 3, 6, 1, 5, 5, 7, 3, 4},
		{1, 3, 6, 1, 5, 5, 7, 3, 8},
		{1, 3, 6, 1, 5, 5, 7, 3, 9},
		{1, 3, 6, 1, 5, 5, 7, 3, 17},
	}))
	list := derCtx3(t, derSeq(t,
		oneElement, badOID, altName,
		byOID[kindOf(extTagBasicConstraints).oid.String()], byOID[kindOf(extTagKeyUsage).oid.String()], eku,
		byOID[kindOf(extTagSubjectKeyID).oid.String()], byOID[kindOf(extTagAuthorityKeyID).oid.String()],
	))
	c, err := DecodeDER(p.with(6, list).cert(t))
	if err != nil {
		t.Fatalf("DecodeDER: %v", err)
	}
	id := make([]byte, keyIDSize)
	want := Extensions{
		BasicConstraints{}, KeyUsage(0), ExtendedKeyUsage{1, 2, 3, 4, 5, 6}, SubjectKeyID(id), AuthorityKeyID(id),
	}
	if !slices.EqualFunc(c.Extensions, want, func(a, b Extension) bool { return a.tag() == b.tag() }) {
		t.Fatalf("extensions = %v, want the order they came in", c.Extensions)
	}
	if got, _ := c.Extensions.ExtendedKeyUsage(); !slices.Equal(got, ExtendedKeyUsage{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("ExtendedKeyUsage = %v, want the six purposes", got)
	}
}

// derDN refuses a Matter id that is not hex, skips an attribute it cannot
// read or does not know, and reads a domainComponent and a
// PrintableString under their tags — parseSubjectOrIssuer
// (Certificate.ts:302-382 at 2fc8945be).
func TestDERDistinguishedNameEdges(t *testing.T) {
	t.Parallel()
	attr := func(oid asn1.ObjectIdentifier, tag int, value string) []byte {
		return derSet(t, derSeq(t, derMust(t, oid), derRaw(t, asn1.ClassUniversal, tag, false, []byte(value))))
	}
	name := func(rdns ...[]byte) asn1.RawValue {
		var v asn1.RawValue
		if _, err := asn1.Unmarshal(derSeq(t, rdns...), &v); err != nil {
			t.Fatalf("name: %v", err)
		}
		return v
	}
	// The Matter ids are exactly 16 uppercase hex digits, a CAT exactly 8
	// with a version other than 0 — parseMatterRdnHex and
	// CaseAuthenticatedTag.isValid (Certificate.ts:242-249, :331-339,
	// :354-358 at 2fc8945be).
	for _, oid := range []asn1.ObjectIdentifier{oidMatterNodeID, oidMatterICACID, oidMatterRCACID, oidMatterFabricID, oidMatterVVSID, oidMatterFirmwareSigningID} {
		for _, v := range []string{"zz", "ab", "AB", "00000000000000ab", "000000000000000AB", "0x000000000000AB", "+00000000000000A"} {
			if _, err := derDN(name(attr(oid, asn1.TagUTF8String, v))); err == nil || !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "expected exactly 16 uppercase hexadecimal digits") {
				t.Fatalf("derDN(%v = %q) = %v, want the 16-digit refusal", oid, v, err)
			}
		}
	}
	for _, v := range []string{"zz", "0001", "0001000a", "000100001", "+0010001"} {
		if _, err := derDN(name(attr(oidMatterCASEAuthTag, asn1.TagUTF8String, v))); err == nil || !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "expected exactly 8 uppercase hexadecimal digits") {
			t.Fatalf("derDN(CAT = %q) = %v, want the 8-digit refusal", v, err)
		}
	}
	if _, err := derDN(name(attr(oidMatterCASEAuthTag, asn1.TagUTF8String, "ABCD0000"))); err == nil || !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "invalid CASE Authenticated Tag") {
		t.Fatalf("derDN(CAT version 0) = %v, want the invalid-CAT refusal", err)
	}
	if cat, err := derDN(name(attr(oidMatterCASEAuthTag, asn1.TagUTF8String, "ABCD0001"))); err != nil || !slices.Equal(cat.CASEAuthTags(), []uint32{0xABCD0001}) {
		t.Fatalf("derDN(CAT ABCD0001) = %+v, %v", cat, err)
	}
	if _, err := derDN(asn1.RawValue{Bytes: []byte{0xff}}); err == nil || !strings.Contains(err.Error(), "invalid subject/issuer structure") {
		t.Fatalf("derDN(unreadable) = %v", err)
	}
	dn, err := derDN(name(
		derRaw(t, asn1.ClassUniversal, asn1.TagSet, true, []byte{0xff}),                                         // RDN unreadable: skipped
		derSet(t, derSeq(t, derMust(t, oidDomainComponent))),                                                    // one element: skipped
		derSet(t, derSeq(t, derRaw(t, asn1.ClassUniversal, asn1.TagOID, false, []byte{0x80}), derMust(t, "x"))), // OID unreadable: skipped
		attr(asn1.ObjectIdentifier{2, 5, 4, 99}, asn1.TagUTF8String, "x"),                                       // unknown X.520 type: skipped
		attr(asn1.ObjectIdentifier{1, 2, 3}, asn1.TagUTF8String, "x"),                                           // not X.520: skipped
		attr(oidDomainComponent, asn1.TagIA5String, "example"),
		attr(asn1.ObjectIdentifier{2, 5, 4, 3}, asn1.TagPrintableString, "cn"),
	))
	if err != nil {
		t.Fatalf("derDN: %v", err)
	}
	if want := []DNTag{16, 129}; !slices.Equal(tagsOf(dn), want) {
		t.Fatalf("Order = %v, want %v", tagsOf(dn), want)
	}
	if got := textsOf(dn); !slices.Equal(got, []string{"example", "cn"}) {
		t.Fatalf("attributes = %v", got)
	}
	// A repeated single-valued Matter attribute is refused in DER as in
	// TLV (matter.js Certificate.ts parseSubjectOrIssuer, "more than once"
	// — OperationalCertificateVerifyTest.ts:1014-1019 at 2fc8945be); a
	// repeated standard attribute is kept, every value in order
	// (DistinguishedNameTest.ts:203-237).
	for _, oid := range []asn1.ObjectIdentifier{oidMatterNodeID, oidMatterICACID, oidMatterRCACID, oidMatterFabricID, oidMatterVVSID, oidMatterFirmwareSigningID} {
		_, err := derDN(name(attr(oid, asn1.TagUTF8String, "0000000000000001"), attr(oidMatterFabricID, asn1.TagUTF8String, "00000000000000AB"), attr(oid, asn1.TagUTF8String, "0000000000000002")))
		if err == nil || !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "repeated") {
			t.Fatalf("derDN(%v twice) = %v, want the repeated refusal", oid, err)
		}
	}
	dn, err = derDN(name(
		attr(asn1.ObjectIdentifier{2, 5, 4, 3}, asn1.TagUTF8String, "A"),
		attr(asn1.ObjectIdentifier{2, 5, 4, 11}, asn1.TagUTF8String, "Unit 1"),
		attr(oidMatterNodeID, asn1.TagUTF8String, "0000000000000001"),
		attr(oidDomainComponent, asn1.TagIA5String, "example"),
		attr(asn1.ObjectIdentifier{2, 5, 4, 11}, asn1.TagUTF8String, "Unit 2"),
		attr(oidMatterFabricID, asn1.TagUTF8String, "00000000000000AB"),
		attr(asn1.ObjectIdentifier{2, 5, 4, 3}, asn1.TagUTF8String, "B"),
		attr(oidDomainComponent, asn1.TagIA5String, "com"),
	))
	if err != nil {
		t.Fatalf("derDN(repeated standard attributes): %v", err)
	}
	if want := []DNTag{1, 8, DNNodeID, 16, 8, DNFabricID, 1, 16}; !slices.Equal(tagsOf(dn), want) { // commonName 1, organizationalUnitName 8
		t.Fatalf("Order = %v, want %v", tagsOf(dn), want)
	}
	// matter-firmware-signing-id is read from DER (asn.ts:98-99;
	// OperationalCertificateVerifyTest.ts:864-879 at 2fc8945be) and is an
	// entry of the name here.
	fw, err := derDN(name(attr(oidMatterNodeID, asn1.TagUTF8String, "0000000000000001"), attr(oidMatterFirmwareSigningID, asn1.TagUTF8String, "FFFFFFFFFFFFFFFF")))
	if err != nil || !fw.Has(DNFirmwareSigningID) || !slices.Equal(fw, DistinguishedName{{Tag: DNNodeID, ID: 1}, {Tag: DNFirmwareSigningID, ID: 0xFFFF_FFFF_FFFF_FFFF}}) {
		t.Fatalf("derDN(firmware signing id) = %+v, %v", fw, err)
	}
	if want := []DNTag{1, 8, DNNodeID, 16, 8, DNFabricID, 1, 16}; !slices.Equal(tagsOf(dn), want) {
		t.Fatalf("Order = %v, want %v", tagsOf(dn), want)
	}
	values := textsOf(dn)
	if want := []string{"A", "Unit 1", "example", "Unit 2", "B", "com"}; !slices.Equal(values, want) {
		t.Fatalf("Attributes = %v, want %v", values, want)
	}
}

// A root whose extended key usage names no purpose Matter knows is read without
// one, as matter.js reads it
// (packages/protocol/src/certificate/kinds/Certificate.ts:566-568 at
// 2fc8945be), and verifies as it came. Its TLV form lacks the extension its
// signature covers, and is refused by that signature.
func TestRootWithAnUnknownKeyPurposeIsRefusedInTLVByItsSignature(t *testing.T) {
	t.Parallel()
	key := certificatesMintKey(t, "root with an unknown key purpose")
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	p := derPartsOf(t, certificatesExternalDER(t, "RCAC")).with(5, spki)
	list := derChildrenOf(t, derChildrenOf(t, p.fields[p.idx(6)])[0])
	list = append(list, derExt(t, kindOf(extTagExtendedKeyUsage).oid, derMust(t, []asn1.ObjectIdentifier{{1, 3, 6, 1, 5, 5, 7, 3, 17}})))
	p = p.with(6, derCtx3(t, derSeq(t, list...)))
	digest := sha256.Sum256(p.tbs(t))
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	p.sig = derSigBits(t, sig)

	c := certificatesDecodeDER(t, p.cert(t))
	if usage, ok := c.Extensions.ExtendedKeyUsage(); ok {
		t.Errorf("extended key usage %v, want none", usage)
	}
	if err := ValidateRCAC(c); err != nil {
		t.Errorf("ValidateRCAC as it came: %v", err)
	}
	fromTLV, err := Decode(c.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateRCAC(fromTLV); !errors.Is(err, ErrInvalidRCAC) || !strings.Contains(err.Error(), "self-signature invalid") {
		t.Errorf("ValidateRCAC of its TLV form: %v, want its signature refused", err)
	}
}

func TestEncodeDERRefusals(t *testing.T) {
	t.Parallel()
	base := certificatesDecodeDER(t, certificatesExternalDER(t, "RCAC"))

	short := *base
	short.Signature = base.Signature[:10]
	if _, err := EncodeDER(&short); err == nil || !strings.Contains(err.Error(), "signature length") {
		t.Fatalf("EncodeDER(short signature) = %v", err)
	}

	repeated := *base
	repeated.TBSDER = nil
	repeated.Extensions = append(slices.Clone(base.Extensions), KeyUsageDigitalSignature)
	if _, err := EncodeDER(&repeated); !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "extension 2 repeated") {
		t.Fatalf("EncodeDER(two key usages) = %v", err)
	}

	huge := *base
	huge.TBSDER = nil
	huge.Subject = DistinguishedName{{Tag: DNRCACID, ID: base.Subject.RCACID()}, {Tag: 3, Text: strings.Repeat("x", 600)}}
	if _, err := EncodeDER(&huge); err == nil || !strings.Contains(err.Error(), "more than 600") {
		t.Fatalf("EncodeDER(over 600 bytes) = %v", err)
	}
}

// The TLV encoder refuses what no certificate can have, as it is refused when
// it is read: an unknown attribute, an extension twice, an entry that is none.
func TestEncodeRefusesWhatNoCertificateHas(t *testing.T) {
	t.Parallel()
	if _, err := Encode(nil); !errors.Is(err, ErrMalformed) {
		t.Fatalf("Encode(nil) = %v", err)
	}
	base := certificatesDecodeDER(t, certificatesExternalDER(t, "RCAC"))
	cases := []struct {
		name  string
		tweak func(c *Certificate)
		want  string
	}{
		{"issuer CAT over 32 bits", func(c *Certificate) { c.Issuer = with(c.Issuer, DNCASEAuthTag, 1<<32) }, "issuer: "},
		{"subject unknown tag", func(c *Certificate) { c.Subject = DistinguishedName{{Tag: 99}} }, "unknown DN tag"},
		{"extension twice", func(c *Certificate) { c.Extensions = append(slices.Clone(c.Extensions), KeyUsage(0)) }, "extension 2 repeated"},
		{"no extension", func(c *Certificate) { c.Extensions = append(slices.Clone(c.Extensions), nil) }, "an extension that is none"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := *base
			tc.tweak(&c)
			if _, err := Encode(&c); err == nil || !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Encode = %v, want ErrMalformed containing %q", err, tc.want)
			}
		})
	}
}

// Names and extensions are written as they are listed, every one of them, in TLV
// and in X.509 alike: here in an order that is not the tags', with two future
// extensions apart.
func TestEncodeWritesNamesAndExtensionsAsListed(t *testing.T) {
	t.Parallel()
	c := *certificatesDecodeDER(t, certificatesExternalDER(t, "RCAC"))
	c.TBSDER = nil
	c.Subject = DistinguishedName{
		{Tag: DNRCACID, ID: 1},
		{Tag: 3, Text: "cn"},
		{Tag: DNNodeID, ID: 3},
		{Tag: DNCASEAuthTag, ID: 0xabcd0001},
		{Tag: DNFabricID, ID: 4},
	}
	future := FutureExtension{0x30, 0x09, 0x06, 0x03, 0x55, 0x1d, 0x11, 0x04, 0x02, 0x30, 0x00}
	c.Extensions = Extensions{
		future,
		AuthorityKeyID(bytes.Repeat([]byte{1}, keyIDSize)),
		SubjectKeyID(bytes.Repeat([]byte{2}, keyIDSize)),
		ExtendedKeyUsage{KeyPurposeClientAuth},
		future,
		KeyUsageKeyCertSign,
		BasicConstraints{IsCA: true, HasPathLen: true},
	}

	raw, err := Encode(&c)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	back, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !slices.Equal(back.Subject, c.Subject) {
		t.Fatalf("subject = %v, want %v", back.Subject, c.Subject)
	}
	if !reflect.DeepEqual(back.Extensions, c.Extensions) {
		t.Fatalf("extensions = %+v, want %+v", back.Extensions, c.Extensions)
	}

	der, err := EncodeDER(&c)
	if err != nil {
		t.Fatalf("EncodeDER: %v", err)
	}
	// The X.509 reader does not read an extension it does not know.
	want := slices.DeleteFunc(slices.Clone(c.Extensions), func(x Extension) bool { return x.tag() == extTagFutureExtension })
	if back := certificatesDecodeDER(t, der); !reflect.DeepEqual(back.Extensions, want) {
		t.Fatalf("extensions from X.509 = %+v, want %+v", back.Extensions, want)
	}
	if n := bytes.Count(der, future); n != 2 {
		t.Fatalf("the certificate has the future extension %d times, want 2", n)
	}
}

func TestVerifierConstructionAndExtractionRefusals(t *testing.T) {
	t.Parallel()
	root := certificatesDecodeDER(t, certificatesExternalDER(t, "RCAC"))
	noc := certificatesDecodeDER(t, certificatesExternalDER(t, "NOC"))

	if _, err := NewVerifierFromRCAC(make([]byte, MaxOperationalCertTLVBytes+1)); err == nil || !strings.Contains(err.Error(), "over the") {
		t.Fatalf("NewVerifierFromRCAC(over the cap) = %v", err)
	}
	if _, err := NewVerifierFromCertificate(nil); err == nil || !strings.Contains(err.Error(), "nil root") {
		t.Fatalf("NewVerifierFromCertificate(nil) = %v", err)
	}
	if _, err := NewVerifierFromCertificate(noc); err == nil || !strings.Contains(err.Error(), "not a root CA") {
		t.Fatalf("NewVerifierFromCertificate(NOC) = %v", err)
	}
	shortSKID := *root
	shortSKID.Extensions = root.Extensions.With(SubjectKeyID(root.Extensions.SubjectKeyID()[:19]))
	if _, err := NewVerifierFromCertificate(&shortSKID); err == nil || !strings.Contains(err.Error(), "160 bit") {
		t.Fatalf("NewVerifierFromCertificate(19-byte SKID) = %v", err)
	}
	badKey := *root
	badKey.PublicKey = []byte{1}
	if _, err := NewVerifierFromCertificate(&badKey); err == nil {
		t.Fatal("NewVerifierFromCertificate(1-byte public key) accepted")
	}

	v, err := NewVerifierFromCertificate(root)
	if err != nil {
		t.Fatalf("NewVerifierFromCertificate: %v", err)
	}
	if _, err := v.Verify(noc.Raw, make([]byte, MaxOperationalCertTLVBytes+1)); err == nil || !strings.Contains(err.Error(), "ICAC is") {
		t.Fatalf("Verify(ICAC over the cap) = %v", err)
	}
	if _, err := v.Verify([]byte{0xff}, nil); err == nil || !strings.Contains(err.Error(), "noc: ") {
		t.Fatalf("Verify(garbage NOC) = %v", err)
	}
}

// ValidateRCAC's refusals, each on the external RCAC with one field
// moved: the checks of connectedhomeip's ValidateChipRCAC
// (CHIPCert.cpp:1131-1143).
func TestValidateRCACRefusals(t *testing.T) {
	t.Parallel()
	root := certificatesDecodeDER(t, certificatesExternalDER(t, "RCAC"))
	noc := certificatesDecodeDER(t, certificatesExternalDER(t, "NOC"))
	if err := ValidateRCAC(root); err != nil {
		t.Fatalf("ValidateRCAC(external RCAC) = %v", err)
	}
	cases := []struct {
		name  string
		tweak func(c *Certificate)
		want  string
	}{
		{"not a root", func(c *Certificate) { *c = *noc }, "not a Root CA"},
		{"issuer id differs", func(c *Certificate) { c.Issuer = with(c.Issuer, DNRCACID, c.Issuer.RCACID()+1) }, "root must be self-signed"},
		{"icac-id in the subject", func(c *Certificate) { c.Subject = with(c.Subject, DNICACID, 0) }, "matter-icac-id"},
		{"fabric id 0 in the subject", func(c *Certificate) { c.Subject = with(c.Subject, DNFabricID, 0) }, "fabric id of 0"},
		{"CATs in the subject", func(c *Certificate) { c.Subject = with(c.Subject, DNCASEAuthTag, 0x0001_0001) }, "CASE Authenticated Tags"},
		// SKID and AKID present and 20 bytes each: matter.js Rcac.ts:112-126
		// and chip (CHIPCert.cpp:143-144, TLVReader.h:481, CHIPCert.h:50)
		// share the refusal.
		{"no subject key id", func(c *Certificate) { c.Extensions = withoutExtension(c.Extensions, extTagSubjectKeyID) }, "subjectKeyIdentifier absent"},
		{"no authority key id", func(c *Certificate) { c.Extensions = withoutExtension(c.Extensions, extTagAuthorityKeyID) }, "authorityKeyIdentifier absent"},
		{"key ids of 19 bytes", func(c *Certificate) {
			c.Extensions = withKeyIDs(c.Extensions, c.Extensions.SubjectKeyID()[:19])
		}, "subjectKeyIdentifier of 19 bytes"},
		{"key ids of 21 bytes", func(c *Certificate) {
			c.Extensions = withKeyIDs(c.Extensions, append(slices.Clone(c.Extensions.SubjectKeyID()), 0))
		}, "subjectKeyIdentifier of 21 bytes"},
		{"authority key id of 19 bytes", func(c *Certificate) {
			c.Extensions = c.Extensions.With(AuthorityKeyID(c.Extensions.AuthorityKeyID()[:19]))
		}, "authorityKeyIdentifier of 19 bytes"},
		{"not a CA", func(c *Certificate) { c.Extensions = c.Extensions.With(BasicConstraints{}) }, "is not a CA"},
		{"no basic constraints", func(c *Certificate) { c.Extensions = withoutExtension(c.Extensions, extTagBasicConstraints) }, "is not a CA"},
		{"no key usage", func(c *Certificate) { c.Extensions = withoutExtension(c.Extensions, extTagKeyUsage) }, "KeyUsage extension absent"},
		{"no keyCertSign", func(c *Certificate) { c.Extensions = c.Extensions.With(KeyUsageDigitalSignature) }, "missing keyCertSign"},
		{"public key unreadable", func(c *Certificate) { c.PublicKey = []byte{1} }, "cannot decode RCAC public key"},
		{"signature short", func(c *Certificate) { c.Signature = c.Signature[:8] }, "signature length"},
		{"TBS not rebuildable", func(c *Certificate) { c.TBSDER, c.Extensions = nil, append(slices.Clone(c.Extensions), KeyUsage(0)) }, "rebuild tbs der"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := *root
			tc.tweak(&c)
			if err := ValidateRCAC(&c); err == nil || !errors.Is(err, ErrInvalidRCAC) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateRCAC = %v, want ErrInvalidRCAC containing %q", err, tc.want)
			}
		})
	}
}

func TestCreateCSRRefusesANilKey(t *testing.T) {
	t.Parallel()
	if _, err := CreateCSR(nil, nil); !errors.Is(err, ErrMalformed) {
		t.Fatalf("CreateCSR(nil) = %v", err)
	}
}

// withoutExtension is e less its extensions with tag.
func withoutExtension(e Extensions, tag uint8) Extensions {
	return slices.DeleteFunc(slices.Clone(e), func(x Extension) bool { return x.tag() == tag })
}

// withKeyIDs is e with id for its key and its issuer's.
func withKeyIDs(e Extensions, id []byte) Extensions {
	return e.With(SubjectKeyID(id)).With(AuthorityKeyID(id))
}
