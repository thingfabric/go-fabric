// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

// A port of matter.js packages/protocol/test/certificate/PqcAttestationCertificatesTest.ts at
// effbe2151: the traditional-certificate refusals of its "Annex H examples"
// and "parsing" groups — parseAttCert (Paa/Pai/Dac.fromAsn1 and
// Certificate.parseAsn1Certificate), P256Key (publicKey) and VerifySignedBy
// (verifySignature). The PQC Phase 1 cases are
// pqc_parity_matterjs_test.go's.

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// pqcTraditionalPAI is buildChain({ paa: "ECDSA-P256", pai: "ECDSA-P256" })
// (PqcAttestationCertificatesTest.ts:898-960): a P-256 PAI and the key of
// the PAA that signed it.
func pqcTraditionalPAI(t *testing.T) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	chain, err := secattestation.BuildTestChain(0xfff1, 0x8000)
	if err != nil {
		t.Fatalf("BuildTestChain: %v", err)
	}
	return chain.PAI, secattestation.TestPAANoVIDPrivateKey
}

// pqcRewrite is the test's hex surgery: from must occur exactly count
// times, every occurrence becomes to.
func pqcRewrite(t *testing.T, der []byte, from, to string, count int) []byte {
	t.Helper()
	h := hex.EncodeToString(der)
	if n := strings.Count(h, from); n != count {
		t.Fatalf("%s occurs %d times, want %d", from, n, count)
	}
	out, err := hex.DecodeString(strings.ReplaceAll(h, from, to))
	if err != nil {
		t.Fatalf("hex: %v", err)
	}
	return out
}

// pqcResign is ecSignedPai (PqcAttestationCertificatesTest.ts:260-269): the
// PAI's TBSCertificate with alter applied to its elements, re-signed with
// ECDSA SHA-256 by the PAA key as X509.sign does. elements are the TBS
// children: version, serial, signature, issuer, validity, subject,
// subjectPublicKeyInfo, extensions.
func pqcResign(t *testing.T, pai []byte, key *ecdsa.PrivateKey, alter func(elements [][]byte)) []byte {
	t.Helper()
	c, err := x509.ParseCertificate(pai)
	if err != nil {
		t.Fatalf("parse PAI: %v", err)
	}
	var tbs asn1.RawValue
	if _, err := asn1.Unmarshal(c.RawTBSCertificate, &tbs); err != nil {
		t.Fatalf("tbs: %v", err)
	}
	var elements [][]byte
	for rest := tbs.Bytes; len(rest) > 0; {
		var e asn1.RawValue
		if rest, err = asn1.Unmarshal(rest, &e); err != nil {
			t.Fatalf("tbs element: %v", err)
		}
		elements = append(elements, e.FullBytes)
	}
	alter(elements)
	seq := func(parts ...[]byte) []byte {
		out, err := asn1.Marshal(asn1.RawValue{Tag: asn1.TagSequence, IsCompound: true, Bytes: bytes.Join(parts, nil)})
		if err != nil {
			t.Fatalf("sequence: %v", err)
		}
		return out
	}
	newTBS := seq(elements...)
	digest := sha256.Sum256(newTBS)
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	bits, err := asn1.Marshal(asn1.BitString{Bytes: sig, BitLength: 8 * len(sig)})
	if err != nil {
		t.Fatalf("signature: %v", err)
	}
	return seq(newTBS, elements[2], bits)
}

func pqcHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex: %v", err)
	}
	return b
}

// pqcSPKI is { type: { algorithm, curve }, bytes: DerBitString(key) }.
func pqcSPKI(t *testing.T, algorithm, curve string, key []byte) []byte {
	t.Helper()
	algo, err := asn1.Marshal(asn1.RawValue{Tag: asn1.TagSequence, IsCompound: true, Bytes: pqcHex(t, algorithm+curve)})
	if err != nil {
		t.Fatalf("algorithm: %v", err)
	}
	bits, err := asn1.Marshal(asn1.BitString{Bytes: key, BitLength: 8 * len(key)})
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	out, err := asn1.Marshal(asn1.RawValue{Tag: asn1.TagSequence, IsCompound: true, Bytes: append(algo, bits...)})
	if err != nil {
		t.Fatalf("spki: %v", err)
	}
	return out
}

func pqcECKey(t *testing.T, pai []byte) []byte {
	t.Helper()
	c, err := x509.ParseCertificate(pai)
	if err != nil {
		t.Fatalf("parse PAI: %v", err)
	}
	k, err := P256Key(c)
	if err != nil {
		t.Fatalf("PAI key: %v", err)
	}
	b, err := k.Bytes()
	if err != nil {
		t.Fatalf("PAI key bytes: %v", err)
	}
	return b
}

// The OBJECT IDENTIFIER encodings the test splices in (with tag and length).
const (
	pqcOIDUnknown     = "06032a0304"           // 1.2.3.4, ObjectId("2a0304")
	pqcOIDEcPublicKey = "06072a8648ce3d0201"   // X962.PublicKeyAlgorithmEcPublicKey
	pqcOIDPrime256v1  = "06082a8648ce3d030107" // X962.PublicKeyAlgorithmEcPublicKeyP256 curve
	pqcOIDSecp384r1   = "06052b81040022"       // ObjectId("2b81040022")
)

// TestPqcAttestationCertificatesAnnexHExamples is the traditional part of
// the describe "Annex H examples" (PqcAttestationCertificatesTest.ts:69).
// matter.js runs it with PQC Phase 1 enabled; Go parses attestation
// certificates as traditional ones only, which these cases need.
func TestPqcAttestationCertificatesAnnexHExamples(t *testing.T) {
	t.Run("rejects a DAC key of an unsupported algorithm", func(t *testing.T) {
		pai, paaKey := pqcTraditionalPAI(t)
		key := pqcECKey(t, pai)
		der := pqcResign(t, pai, paaKey, func(e [][]byte) {
			e[6] = pqcSPKI(t, pqcOIDUnknown, pqcOIDPrime256v1, key)
		})
		// Dac.fromAsn1 refuses the key when it constructs the DAC
		// (AttestationCertificates.ts:241-247); Go parses the certificate and
		// refuses the key where it reads it, P256Key.
		dac, err := parseAttCert(der, kindPAI, true)
		if err != nil {
			return
		}
		if _, err := P256Key(dac.x509); err == nil {
			t.Fatal("a DAC with a key of algorithm 1.2.3.4 was accepted")
		}
	})
	t.Run("rejects ML-DSA certificates where only traditional certificates are allowed", func(t *testing.T) {
		PQCFeatureOffParse(t, PQCExample(t, "paiMlDsa44ByPaaMlDsa44").Raw)
	})
}

// PQCFeatureOffParse holds parseAttCert to refusing der, an ML-DSA PAI,
// while PQC Phase 1 is off. Noc.fromAsn1 has no Go counterpart (Go parses no
// operational certificate from DER), and the traditional
// Certificate.parseAsn1Certificate is the ledger's (controller/dcl's
// 600-byte parse); with PQC Phase 1 off the attestation parser refuses
// ML-DSA as well.
func PQCFeatureOffParse(t *testing.T, der []byte) {
	t.Helper()
	if _, err := parseAttCert(der, kindPAI, true); !errors.Is(err, ErrMLDSAAttestationDisabled) {
		t.Fatalf("parseAttCert = %v, want ErrMLDSAAttestationDisabled", err)
	}
}

// TestPqcAttestationCertificatesParsing is the traditional part of the
// describe "parsing" (PqcAttestationCertificatesTest.ts:186).
func TestPqcAttestationCertificatesParsing(t *testing.T) {
	t.Run("refuses a public key of an unsupported algorithm", func(t *testing.T) {
		pai, paaKey := pqcTraditionalPAI(t)
		key := pqcECKey(t, pai)
		der := pqcResign(t, pai, paaKey, func(e [][]byte) {
			e[6] = pqcSPKI(t, pqcOIDUnknown, pqcOIDPrime256v1, key)
		})
		c := certificatesParse(t, der, true)
		if _, err := P256Key(c.x509); err == nil {
			t.Fatal("P256Key accepted a key of algorithm 1.2.3.4")
		}
	})
	t.Run("refuses an EC key on an unsupported curve", func(t *testing.T) {
		pai, paaKey := pqcTraditionalPAI(t)
		key := pqcECKey(t, pai)
		der := pqcResign(t, pai, paaKey, func(e [][]byte) {
			e[6] = pqcSPKI(t, pqcOIDEcPublicKey, pqcOIDSecp384r1, key)
		})
		// matter.js parses the certificate and refuses the key on access;
		// crypto/x509 already cannot place the P-256 point on secp384r1.
		c, err := parseAttCert(der, kindPAI, true)
		if err != nil {
			return
		}
		if _, err := P256Key(c.x509); err == nil {
			t.Fatal("P256Key accepted a key on secp384r1")
		}
	})
	t.Run("refuses to verify a signature of an unsupported algorithm", func(t *testing.T) {
		// The certificate names another algorithm than it was signed with
		// (PqcAttestationCertificatesTest.ts:296).
		pai, paaKey := pqcTraditionalPAI(t)
		sha384, err := asn1.Marshal(asn1.RawValue{Tag: asn1.TagSequence, IsCompound: true, Bytes: pqcHex(t, "06082a8648ce3d040303")})
		if err != nil {
			t.Fatalf("algorithm: %v", err)
		}
		der := pqcResign(t, pai, paaKey, func(e [][]byte) { e[2] = sha384 })
		c := certificatesParse(t, der, true)
		if err := VerifySignedBy(c.x509, &paaKey.PublicKey); err == nil || !strings.Contains(err.Error(), "ecdsa-with-SHA256") {
			t.Fatalf("VerifySignedBy = %v, want the unsupported signature algorithm", err)
		}
	})
	t.Run("rejects a signature algorithm that is not an OBJECT IDENTIFIER", func(t *testing.T) {
		pai, _ := pqcTraditionalPAI(t)
		altered := pqcRewrite(t, pai, "300a06082a8648ce3d040302", "300a02082a8648ce3d040302", 2)
		if _, err := parseAttCert(altered, kindPAI, true); err == nil {
			t.Fatal("parseAttCert accepted a signature algorithm tagged INTEGER")
		}
	})
	// The cases "rejects ${description}" of the table,
	// PqcAttestationCertificatesTest.ts:319-341.
	for _, c := range []struct{ description, from, to string }{
		{"a public key algorithm that is not an OBJECT IDENTIFIER", "06072a8648ce3d0201", "02072a8648ce3d0201"},
		{"a curve that is not an OBJECT IDENTIFIER", "06082a8648ce3d030107", "02082a8648ce3d030107"},
		{"an EC key BIT STRING with unused bits", "0342000", "0342010"},
	} {
		t.Run("rejects "+c.description, func(t *testing.T) {
			pai, _ := pqcTraditionalPAI(t)
			if _, err := parseAttCert(pqcRewrite(t, pai, c.from, c.to, 1), kindPAI, true); err == nil {
				t.Fatalf("parseAttCert accepted %s", c.description)
			}
		})
	}
	t.Run("rejects a traditional attestation certificate larger than 600 bytes", func(t *testing.T) {
		pai, paaKey := pqcTraditionalPAI(t)
		// futureExtension: DerObject("2a0304", { value: new Uint8Array(200) }).
		ext, err := asn1.Marshal(struct {
			ID    asn1.ObjectIdentifier
			Value []byte
		}{asn1.ObjectIdentifier{1, 2, 3, 4}, make([]byte, 200)})
		if err != nil {
			t.Fatalf("extension: %v", err)
		}
		bulky := pqcResign(t, pai, paaKey, func(e [][]byte) {
			var outer, list asn1.RawValue
			if _, err := asn1.Unmarshal(e[7], &outer); err != nil {
				t.Fatalf("extensions: %v", err)
			}
			if _, err := asn1.Unmarshal(outer.Bytes, &list); err != nil {
				t.Fatalf("extension list: %v", err)
			}
			list = asn1.RawValue{Tag: asn1.TagSequence, IsCompound: true, Bytes: append(list.Bytes, ext...)}
			inner, err := asn1.Marshal(list)
			if err != nil {
				t.Fatalf("extension list: %v", err)
			}
			if e[7], err = asn1.Marshal(asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 3, IsCompound: true, Bytes: inner}); err != nil {
				t.Fatalf("extensions: %v", err)
			}
		})
		if len(bulky) <= 600 {
			t.Fatalf("bulky PAI is %d bytes, want more than 600", len(bulky))
		}
		if _, err := parseAttCert(bulky, kindPAI, true); err == nil || !strings.Contains(err.Error(), "at most 600") {
			t.Fatalf("parseAttCert = %v, want the 600 byte limit", err)
		}
	})
}
