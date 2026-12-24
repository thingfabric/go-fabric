// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation_test

// A port of matter.js packages/protocol/test/certificate/DeviceAttestationValidatorTest.ts at
// effbe2151: DeviceAttestationValidator.validate, check for check, on a PAI/DAC/CD fixture.
//
// The Go surface differs in three places, the behaviour does not: the
// chain is minted by this package's buildChain under the CSA test PAA
// FFF1 (matter.js: AttestationCertificateManager under TestCert_PAA_NoVID);
// matter.js's DclCertificateService is an attestation.StaticStore (its
// isProduction flag is PAA.Production, acceptsTestCertificates is
// AcceptsTestCertificates, fetchedAt is FetchedAt); and the signed DCL CRLs of the
// revocation cases are the Revocations interface the validator queries,
// answered by davRevocations with the (issuer SKID, serial, issuer DN)
// triples the matter.js test puts in its CRLs.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// davFixture is the before() fixture: a valid chain, CD, nonce and signature.
func davFixture(t *testing.T) fixture {
	t.Helper()
	return newFixture(t, defaultSpec(), defaultCD())
}

// davReject validates and requires an *attestation.Error of check whose
// message matches pattern (the matter.js rejectedWith regex).
func davReject(t *testing.T, f fixture, check attestation.Check, pattern string) {
	t.Helper()
	_, err := attestation.Validate(context.Background(), f.ctx, f.data)
	var ae *attestation.Error
	if !errors.As(err, &ae) {
		t.Fatalf("Validate = %v, want a DeviceAttestationError %s", err, check)
	}
	if ae.Check != check || !regexp.MustCompile(pattern).MatchString(ae.Message) {
		t.Fatalf("Validate = %s %q, want %s /%s/", ae.Check, ae.Message, check, pattern)
	}
}

func davPass(t *testing.T, f fixture) attestation.Result {
	t.Helper()
	res, err := attestation.Validate(context.Background(), f.ctx, f.data)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return res
}

func davFinding(res attestation.Result, check attestation.Check) *attestation.Finding {
	for i := range res.Findings {
		if res.Findings[i].Check == check {
			return &res.Findings[i]
		}
	}
	return nil
}

// davWithCD re-signs the attestation elements over cd (buildAttestationWithCd, DeviceAttestationValidatorTest.ts:174-182).
func davWithCD(t *testing.T, f fixture, dacKey *ecdsa.PrivateKey, cd []byte) fixture {
	t.Helper()
	f.data.Elements = elements(t, cd, f.data.Nonce)
	f.data.Signature = sign(t, dacKey, f.data.Elements, f.ctx.Challenge)
	return f
}

// davFixtureWithKey is davFixture that also returns the DAC key.
func davFixtureWithKey(t *testing.T) (fixture, *ecdsa.PrivateKey) {
	t.Helper()
	dac, pai, key := buildChain(t, defaultSpec())
	challenge, nonce := make([]byte, 16), make([]byte, 32)
	_, _ = rand.Read(challenge)
	_, _ = rand.Read(nonce)
	el := elements(t, buildCD(t, defaultCD()), nonce)
	return fixture{
		ctx: attestation.Context{Challenge: challenge, Store: attestation.TestStore()},
		data: attestation.Data{
			DAC: dac, PAI: pai, Elements: el, Signature: sign(t, key, el, challenge), Nonce: nonce,
			VendorID: new(datatype.VendorID(0xFFF1)), ProductID: new(uint16(0x8000)),
		},
	}, key
}

func davParse(t *testing.T, der []byte) *x509.Certificate {
	t.Helper()
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// davSerial is the DER INTEGER content of the certificate's serial, the
// bytes matter.js reads as cert.serialNumber.
func davSerial(t *testing.T, c *x509.Certificate) []byte {
	t.Helper()
	b, err := asn1.Marshal(c.SerialNumber)
	if err != nil {
		t.Fatal(err)
	}
	return b[2:]
}

// davRevocations revokes (issuer SKID, serial, issuer DN) triples — the
// entries of the CRLs the matter.js test signs (buildSignedTestCrl).
type davRevocations struct {
	*attestation.StaticStore
	revoked map[string]bool
}

func davKey(akid, serial []byte, issuerDN string) string {
	return strings.ToUpper(hex.EncodeToString(akid)) + "|" + strings.ToUpper(hex.EncodeToString(serial)) + "|" + issuerDN
}

func (d davRevocations) IsRevoked(_ context.Context, akid, serial, issuer []byte) (bool, error) {
	return d.revoked[davKey(akid, serial, strings.ToUpper(hex.EncodeToString(issuer)))], nil
}

func davIssuerDN(c *x509.Certificate) string { return strings.ToUpper(hex.EncodeToString(c.RawIssuer)) }

// davResign replaces the 65-byte subject key of der by its copy with the
// point marker 0x05 and re-signs the TBS with key (the brokenPai, DeviceAttestationValidatorTest.ts:255-274).
func davResign(t *testing.T, der []byte, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	var cert struct {
		TBS asn1.RawValue
		Alg asn1.RawValue
		Sig asn1.BitString
	}
	if _, err := asn1.Unmarshal(der, &cert); err != nil {
		t.Fatal(err)
	}
	tbs := bytes.Clone(cert.TBS.FullBytes)
	i := bytes.Index(tbs, []byte{0x03, 0x42, 0x00, 0x04})
	if i < 0 {
		t.Fatal("no subject public key")
	}
	tbs[i+3] = 0x05
	digest := sha256.Sum256(tbs)
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	cert.TBS = asn1.RawValue{FullBytes: tbs}
	cert.Sig = asn1.BitString{Bytes: sig, BitLength: 8 * len(sig)}
	out, err := asn1.Marshal(cert)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestDeviceAttestationValidatorMalformedPeerCertificates: describe
// "malformed peer certificates" (DeviceAttestationValidatorTest.ts:222).
func TestDeviceAttestationValidatorMalformedPeerCertificates(t *testing.T) {
	t.Parallel()
	t.Run("throws CertificateUnparseable when the device returns an empty PAI", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.PAI = []byte{}
		davReject(t, f, attestation.CertificateUnparseable, `Device returned an empty PAI certificate`)
	})
	t.Run("throws CertificateUnparseable when the device returns an empty DAC", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.DAC = []byte{}
		davReject(t, f, attestation.CertificateUnparseable, `Device returned an empty DAC certificate`)
	})
	t.Run("throws CertificateUnparseable when the DAC's public key is malformed", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		// 05 for 04 before the key: no point form crypto/x509 knows
		// (DeviceAttestationValidatorTest.ts:242-245).
		broken := bytes.Clone(f.data.DAC)
		broken[bytes.Index(broken, []byte{0x03, 0x42, 0x00, 0x04})+3] = 0x05
		f.data.DAC = broken
		davReject(t, f, attestation.CertificateUnparseable, `The DAC does not parse`)
	})
	t.Run("throws CertificateUnparseable when the PAI is signed but its public key is unreadable", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.PAI = davResign(t, f.data.PAI, secattestation.TestPAAFFF1PrivateKey)
		// matter.js reads the PAI key in the chain step and expects "PAI
		// whose public key cannot be read" (DeviceAttestationValidatorTest.ts:287-288); crypto/x509 reads the
		// key while parsing, so the Go validator reports the same check one
		// step earlier with the step-1 message. The check, which the test
		// says must survive (:286), is the same.
		davReject(t, f, attestation.CertificateUnparseable, `The PAI does not parse`)
	})
	t.Run("throws CertificateUnparseable when the device returns a truncated PAI", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.PAI = f.data.PAI[:20]
		davReject(t, f, attestation.CertificateUnparseable, `The PAI does not parse`)
	})
}

// TestDeviceAttestationValidatorMalformedElements: describe "malformed
// attestation elements" (DeviceAttestationValidatorTest.ts:309).
func TestDeviceAttestationValidatorMalformedElements(t *testing.T) {
	t.Parallel()
	t.Run("throws AttestationElementsUnparseable when the elements are not valid TLV", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.Elements, _ = hex.DecodeString("15300102") // DeviceAttestationValidatorTest.ts:316
		davReject(t, f, attestation.AttestationElementsUnparseable, `AttestationElements does not decode`)
	})
	t.Run("refuses elements of 901 bytes before decoding them, but decodes 900 bytes", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.Elements = make([]byte, 901) // DeviceAttestationValidatorTest.ts:321-336 at effbe2151
		davReject(t, f, attestation.AttestationElementsTooLong, `901 bytes, RESP_MAX is 900`)
		f.data.Elements = make([]byte, 900)
		davReject(t, f, attestation.AttestationElementsUnparseable, `AttestationElements does not decode`)
	})
	t.Run("throws CertificationDeclarationUnparseable when the CD field holds something else", func(t *testing.T) {
		t.Parallel()
		f, key := davFixtureWithKey(t)
		leaked, _ := hex.DecodeString("6c6f63616c686f73743a3131333131") // DeviceAttestationValidatorTest.ts:342
		f = davWithCD(t, f, key, leaked)
		davReject(t, f, attestation.CertificationDeclarationUnparseable, `Certification Declaration does not parse`)
	})
}

// TestDeviceAttestationValidatorPAATrustStore: describe "PAA trust store" (DeviceAttestationValidatorTest.ts:350).
func TestDeviceAttestationValidatorPAATrustStore(t *testing.T) {
	t.Parallel()
	t.Run("throws PaaNotTrusted when PAA is not in trust store", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.ctx.Store = &attestation.StaticStore{}
		davReject(t, f, attestation.PaaNotTrusted, `trust store has no PAA`)
	})
}

// TestDeviceAttestationValidatorChain: describe "certificate chain verification" (DeviceAttestationValidatorTest.ts:368).
func TestDeviceAttestationValidatorChain(t *testing.T) {
	t.Parallel()
	t.Run("throws CertificateChainInvalid for tampered PAI", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.PAI = bytes.Clone(f.data.PAI)
		f.data.PAI[len(f.data.PAI)-5] ^= 0xff // DeviceAttestationValidatorTest.ts:374
		davReject(t, f, attestation.CertificateChainInvalid, `PAI signature verification failed`)
	})
	t.Run("throws CertificateChainInvalid for tampered DAC", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.DAC = bytes.Clone(f.data.DAC)
		f.data.DAC[len(f.data.DAC)-5] ^= 0xff // DeviceAttestationValidatorTest.ts:386
		davReject(t, f, attestation.CertificateChainInvalid, `DAC signature verification failed`)
	})
	t.Run("throws CertificateChainInvalid when DAC is signed by wrong PAI", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		_, otherPAI, _ := buildChain(t, defaultSpec()) // same PAA, other PAI key
		f.data.PAI = otherPAI
		davReject(t, f, attestation.CertificateChainInvalid, `DAC signature verification failed`)
	})
}

// TestDeviceAttestationValidatorValidityPeriod: describe "certificate
// validity period (Step 3b)" (DeviceAttestationValidatorTest.ts:408).
func TestDeviceAttestationValidatorValidityPeriod(t *testing.T) {
	t.Parallel()
	t.Run("passes when DAC notBefore is within PAI and PAA validity window", func(t *testing.T) {
		t.Parallel()
		davPass(t, davFixture(t))
	})
	t.Run("validates that test chain has expected overlapping dates", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		dac, pai, paa := davParse(t, f.data.DAC), davParse(t, f.data.PAI), davParse(t, secattestation.TestPAAFFF1Cert)
		switch {
		case dac.NotBefore.Before(pai.NotBefore):
			t.Fatal("DAC notBefore before PAI notBefore")
		case dac.NotBefore.Before(paa.NotBefore):
			t.Fatal("DAC notBefore before PAA notBefore")
		case !pai.NotAfter.After(dac.NotBefore):
			t.Fatal("PAI notAfter not after DAC notBefore")
		case !paa.NotAfter.After(dac.NotBefore):
			t.Fatal("PAA notAfter not after DAC notBefore")
		}
	})
}

// TestDeviceAttestationValidatorVendorID: describe "VendorID matching" (DeviceAttestationValidatorTest.ts:439).
func TestDeviceAttestationValidatorVendorID(t *testing.T) {
	t.Parallel()
	t.Run("throws VendorIdMismatch when DAC vendorId does not match PAI vendorId", func(t *testing.T) {
		t.Parallel()
		s := defaultSpec()
		s.dacVID = 0xFFF2 // wrongVendorId, DeviceAttestationValidatorTest.ts:77
		f := newFixture(t, s, defaultCD())
		davReject(t, f, attestation.VendorIDMismatch, `the DAC is for vendor 0x[0-9A-F]{4}, its PAI for 0x[0-9A-F]{4}`)
	})
}

// TestDeviceAttestationValidatorNonce: describe "attestation nonce verification" (DeviceAttestationValidatorTest.ts:454).
func TestDeviceAttestationValidatorNonce(t *testing.T) {
	t.Parallel()
	t.Run("passes when attestation nonce matches", func(t *testing.T) {
		t.Parallel()
		davPass(t, davFixture(t))
	})
	t.Run("throws AttestationNonceMismatch when nonce does not match", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.Nonce = make([]byte, 32)
		_, _ = rand.Read(f.data.Nonce)
		davReject(t, f, attestation.AttestationNonceMismatch, `another AttestationNonce`)
	})
}

// TestDeviceAttestationValidatorSignature: describe "attestation signature verification" (DeviceAttestationValidatorTest.ts:477).
func TestDeviceAttestationValidatorSignature(t *testing.T) {
	t.Parallel()
	t.Run("passes with valid signature", func(t *testing.T) {
		t.Parallel()
		davPass(t, davFixture(t))
	})
	t.Run("throws AttestationSignatureInvalid for tampered signature", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.Signature[10] ^= 0xff // DeviceAttestationValidatorTest.ts:490
		davReject(t, f, attestation.AttestationSignatureInvalid, `did not sign this AttestationResponse`)
	})
	t.Run("throws AttestationSignatureInvalid when signed with wrong attestation challenge", func(t *testing.T) {
		t.Parallel()
		f, key := davFixtureWithKey(t)
		wrong := make([]byte, 16)
		_, _ = rand.Read(wrong)
		f.data.Signature = sign(t, key, f.data.Elements, wrong)
		davReject(t, f, attestation.AttestationSignatureInvalid, `did not sign this AttestationResponse`)
	})
	t.Run("throws AttestationSignatureInvalid when signed with wrong key", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		f.data.Signature = sign(t, other, f.data.Elements, f.ctx.Challenge)
		davReject(t, f, attestation.AttestationSignatureInvalid, `did not sign this AttestationResponse`)
	})
}

// TestDeviceAttestationValidatorCDSignature: describe "Certification
// Declaration signature verification" (DeviceAttestationValidatorTest.ts:532).
func TestDeviceAttestationValidatorCDSignature(t *testing.T) {
	t.Parallel()
	t.Run("passes with valid CD signature when signer key is provided", func(t *testing.T) {
		t.Parallel()
		davPass(t, davFixture(t))
	})
	t.Run("refuses a CD from a signer the DCL does not answer for", func(t *testing.T) {
		t.Parallel()
		// attestationWithUnlistedCdSigner (DeviceAttestationValidatorTest.ts:148-168): a random SKID and key.
		f, key := davFixtureWithKey(t)
		other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		id := make([]byte, 20)
		_, _ = rand.Read(id)
		cd := defaultCD()
		cd.signer, cd.signerSKID = other, id
		f = davWithCD(t, f, key, buildCD(t, cd))
		davReject(t, f, attestation.CdSignerUnknown, `which no trusted source names as a CD signer`)
	})
	t.Run("throws CertificationDeclarationSignatureInvalid for CD signed with wrong key", func(t *testing.T) {
		t.Parallel()
		f, key := davFixtureWithKey(t)
		wrongKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		cd := defaultCD()
		cd.signer = wrongKey // the test signer's SKID, another key (DeviceAttestationValidatorTest.ts:551-569)
		f = davWithCD(t, f, key, buildCD(t, cd))
		davReject(t, f, attestation.CertificationDeclarationSignatureInvalid, `Certification Declaration signature verification failed`)
	})
}

// TestDeviceAttestationValidatorCDFields: describe "Certification
// Declaration field validation" (DeviceAttestationValidatorTest.ts:584).
func TestDeviceAttestationValidatorCDFields(t *testing.T) {
	t.Parallel()
	t.Run("passes with matching vendorId and productId", func(t *testing.T) {
		t.Parallel()
		davPass(t, davFixture(t))
	})
	// The BasicInformation cases at effbe2151 (#4939, #4940): a mismatch,
	// or a value the device did not report, is the error finding
	// CertificationDeclarationFieldMismatch, and validation goes on.
	t.Run("reports CertificationDeclarationFieldMismatch when CD vendorId does not match BasicInformation", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.VendorID = new(datatype.VendorID(0xFFF2)) // DeviceAttestationValidatorTest.ts:597 at effbe2151
		davOnlyFieldMismatch(t, davPass(t, f).Findings, `(?i)CD is for vendor_id .*, BasicInformation has VendorID 0xfff2`)
	})
	t.Run("reports CertificationDeclarationFieldMismatch when productId not in CD product_id_array", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.ProductID = new(uint16(0x9999)) // DeviceAttestationValidatorTest.ts:612 at effbe2151
		davOnlyFieldMismatch(t, davPass(t, f).Findings, `(?i)CD's product_id_array is .*, without BasicInformation's ProductID 0x9999`)
	})
	t.Run("throws CertificationDeclarationFieldMismatch when CD vendorId does not match DAC vendorId", func(t *testing.T) {
		t.Parallel()
		f, key := davFixtureWithKey(t)
		cd := defaultCD()
		cd.vid = 0xFFF2 // DeviceAttestationValidatorTest.ts:631-632
		f = davWithCD(t, f, key, buildCD(t, cd))
		f.data.VendorID = new(datatype.VendorID(0xFFF2))
		davReject(t, f, attestation.CertificationDeclarationFieldMismatch, `DAC is for vendor .*, the CD's vendor_id is`)
	})
	t.Run("reports CertificationDeclarationFieldMismatch when the device did not report VendorID", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.VendorID = nil
		davOnlyFieldMismatch(t, davPass(t, f).Findings, `BasicInformation has VendorID \(not reported by the device\)`)
	})
	t.Run("reports CertificationDeclarationFieldMismatch when the device did not report ProductID", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.ProductID = nil
		davOnlyFieldMismatch(t, davPass(t, f).Findings, `BasicInformation's ProductID \(not reported by the device\)`)
	})
	t.Run("keeps the VendorID finding when a later DAC check stops validation", func(t *testing.T) {
		t.Parallel()
		f, key := davFixtureWithKey(t)
		cd := defaultCD()
		cd.vid = 0xFFF2 // DeviceAttestationValidatorTest.ts:677 at effbe2151
		f = davWithCD(t, f, key, buildCD(t, cd))
		f.data.VendorID = nil
		_, err := attestation.Validate(context.Background(), f.ctx, f.data)
		var ae *attestation.Error
		if !errors.As(err, &ae) {
			t.Fatalf("Validate = %v, want a DeviceAttestationError", err)
		}
		if !regexp.MustCompile(`DAC is for vendor .*, the CD's vendor_id is`).MatchString(ae.Message) {
			t.Fatalf("message %q", ae.Message)
		}
		davOnlyFieldMismatch(t, ae.PrecedingFindings, `BasicInformation has VendorID \(not reported by the device\)`)
	})
}

// davOnlyFieldMismatch requires the error findings to be exactly one
// CertificationDeclarationFieldMismatch whose message matches pattern.
func davOnlyFieldMismatch(t *testing.T, findings []attestation.Finding, pattern string) {
	t.Helper()
	var errs []attestation.Finding
	for _, f := range findings {
		if f.Level == attestation.LevelError {
			errs = append(errs, f)
		}
	}
	if len(errs) != 1 || errs[0].Check != attestation.CertificationDeclarationFieldMismatch || !regexp.MustCompile(pattern).MatchString(errs[0].Message) {
		t.Fatalf("error findings %+v, want one CertificationDeclarationFieldMismatch /%s/", errs, pattern)
	}
}

// TestDeviceAttestationValidatorRevocation: describe "certificate revocation checks" (DeviceAttestationValidatorTest.ts:701).
func TestDeviceAttestationValidatorRevocation(t *testing.T) {
	t.Parallel()
	t.Run("throws CertificateRevoked when DAC serial is in revocation list", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		dac := davParse(t, f.data.DAC)
		f.ctx.Store = davRevocations{attestation.TestStore(), map[string]bool{
			davKey(dac.AuthorityKeyId, davSerial(t, dac), davIssuerDN(dac)): true,
		}}
		davReject(t, f, attestation.CertificateRevoked, `The DAC is revoked`)
	})
	t.Run("throws CertificateRevoked when PAI serial is in revocation list", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		pai := davParse(t, f.data.PAI)
		f.ctx.Store = davRevocations{attestation.TestStore(), map[string]bool{
			davKey(pai.AuthorityKeyId, davSerial(t, pai), davIssuerDN(pai)): true,
		}}
		davReject(t, f, attestation.CertificateRevoked, `The PAI is revoked`)
	})
	t.Run("passes when revocation data exists but does not contain DAC or PAI serials", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		dac := davParse(t, f.data.DAC)
		f.ctx.Store = davRevocations{attestation.TestStore(), map[string]bool{
			davKey(dac.AuthorityKeyId, []byte{0xDE, 0xAD, 0xBE, 0xEF}, davIssuerDN(dac)): true, // DeviceAttestationValidatorTest.ts:749
		}}
		davPass(t, f)
	})
	t.Run("passes when no revocation data is available", func(t *testing.T) {
		t.Parallel()
		davPass(t, davFixture(t))
	})
}

// TestDeviceAttestationValidatorFindings: describe "findings model" (DeviceAttestationValidatorTest.ts:822).
func TestDeviceAttestationValidatorFindings(t *testing.T) {
	t.Parallel()
	t.Run("returns findings alongside dacPublicKey on successful validation", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		res := davPass(t, f)
		if res.DACPublicKey == nil || res.Findings == nil {
			t.Fatalf("result %+v", res)
		}
		if !res.DACPublicKey.Equal(davParse(t, f.data.DAC).PublicKey) {
			t.Fatal("dacPublicKey is not the DAC's key")
		}
	})
	t.Run("still throws DeviceAttestationError for hard failures", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.data.Nonce = make([]byte, 32)
		_, _ = rand.Read(f.data.Nonce)
		var ae *attestation.Error
		if _, err := attestation.Validate(context.Background(), f.ctx, f.data); !errors.As(err, &ae) {
			t.Fatalf("Validate = %v, want a DeviceAttestationError", err)
		}
	})
}

// TestDeviceAttestationValidatorTestCDSigner: describe "Matter test CD
// signer" (DeviceAttestationValidatorTest.ts:765-820): the test signer is built in, a recoverable
// TrustedAsTestCertificate under a production-only policy, and its
// signature is still verified.
func TestDeviceAttestationValidatorTestCDSigner(t *testing.T) {
	t.Parallel()
	t.Run("verifies a test-signed CD when test certificates are accepted", func(t *testing.T) {
		t.Parallel()
		if fd := davFinding(davPass(t, davFixture(t)), attestation.TrustedAsTestCertificate); fd != nil {
			t.Fatalf("finding %+v", fd)
		}
	})
	t.Run("verifies a test-signed CD but reports it as TrustedAsTestCertificate when test certificates are not accepted", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.ctx.Store = davTestOnly(true, false)
		res := davPass(t, f)
		var trusted []attestation.Finding
		for _, fd := range res.Findings {
			if fd.Check == attestation.TrustedAsTestCertificate {
				trusted = append(trusted, fd)
			}
		}
		if len(trusted) != 1 || trusted[0].Level != attestation.LevelError || !strings.Contains(trusted[0].Message, "test signer's signature") {
			t.Fatalf("TrustedAsTestCertificate findings %+v", trusted)
		}
		if davFinding(res, attestation.CertificationTypeTest) == nil {
			t.Fatal("no CertificationTypeTest finding")
		}
	})
	t.Run("refuses a test-signed CD with a bad signature also when test certificates are not accepted", func(t *testing.T) {
		t.Parallel()
		f, key := davFixtureWithKey(t)
		forger, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		cd := defaultCD()
		cd.signer = forger // the test signer's SKID, another key
		f = davWithCD(t, f, key, buildCD(t, cd))
		f.ctx.Store = davTestOnly(true, false)
		davReject(t, f, attestation.CertificationDeclarationSignatureInvalid, `Certification Declaration signature verification failed`)
	})
}

// TestDeviceAttestationValidatorCertificationType: describe
// "certification_type findings" (DeviceAttestationValidatorTest.ts:845).
func TestDeviceAttestationValidatorCertificationType(t *testing.T) {
	t.Parallel()
	t.Run("refuses certification_type 3, the first reserved value", func(t *testing.T) {
		t.Parallel()
		f, key := davFixtureWithKey(t)
		cd := defaultCD()
		cd.certType = 3 // DeviceAttestationValidatorTest.ts:846-863, signed by the test signer
		f = davWithCD(t, f, key, buildCD(t, cd))
		davReject(t, f, attestation.CertificationDeclarationFormatInvalid, `certification_type 3 is reserved`)
	})
	t.Run("returns CertificationTypeProvisional warning for provisional CD (type=1)", func(t *testing.T) {
		t.Parallel()
		f, key := davFixtureWithKey(t)
		cd := defaultCD()
		cd.certType = 1 // generate(..., true), DeviceAttestationValidatorTest.ts:869
		f = davWithCD(t, f, key, buildCD(t, cd))
		fd := davFinding(davPass(t, f), attestation.CertificationTypeProvisional)
		if fd == nil || fd.Level != attestation.LevelWarning || !strings.Contains(fd.Message, "provisional") {
			t.Fatalf("finding %+v", fd)
		}
	})
	t.Run("returns CertificationTypeTest info for test CD (type=0)", func(t *testing.T) {
		t.Parallel()
		fd := davFinding(davPass(t, davFixture(t)), attestation.CertificationTypeTest)
		if fd == nil || fd.Level != attestation.LevelInfo || !strings.Contains(fd.Message, "test") {
			t.Fatalf("finding %+v", fd)
		}
	})
}

// davFetchedAt is the TestStore with every PAA's fetchedAt set to at.
func davFetchedAt(at time.Time) *attestation.StaticStore {
	return roots(true, attestation.PAA{DER: secattestation.TestPAAFFF1Cert, FetchedAt: at}, attestation.PAA{DER: secattestation.TestPAANoVIDCert, FetchedAt: at})
}

// TestDeviceAttestationValidatorPAAFetchTime: describe "time-based PAA
// trust store check" (DeviceAttestationValidatorTest.ts:896).
func TestDeviceAttestationValidatorPAAFetchTime(t *testing.T) {
	t.Parallel()
	t.Run("returns PaaTrustStoreTimeMismatch info when PAA was fetched after DAC notBefore", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.ctx.Store = davFetchedAt(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)) // DeviceAttestationValidatorTest.ts:907
		fd := davFinding(davPass(t, f), attestation.PaaTrustStoreTimeMismatch)
		if fd == nil || fd.Level != attestation.LevelInfo || !strings.Contains(fd.Message, "PAA came into the trust store at") {
			t.Fatalf("finding %+v", fd)
		}
	})
	t.Run("does not report PaaTrustStoreTimeMismatch when PAA was fetched before DAC notBefore", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		f.ctx.Store = davFetchedAt(time.Unix(0, 0)) // fetchedAt = 0, DeviceAttestationValidatorTest.ts:925
		if fd := davFinding(davPass(t, f), attestation.PaaTrustStoreTimeMismatch); fd != nil {
			t.Fatalf("finding %+v", fd)
		}
	})
}

// davTestOnly is a store whose PAA FFF1 has Production as given (false is
// addCertificate's isProduction: false); acceptTest is the service's
// acceptsTestCertificates (DclCertificateService.ts:433-435).
func davTestOnly(production, acceptTest bool) *attestation.StaticStore {
	return roots(acceptTest, attestation.PAA{DER: secattestation.TestPAAFFF1Cert, Production: production})
}

// TestDeviceAttestationValidatorTestCertificatePAA: describe
// "test-certificate PAA detection" (DeviceAttestationValidatorTest.ts:934).
// The first row is this module's own: the describe has no case in which
// the finding is emitted.
func TestDeviceAttestationValidatorTestCertificatePAA(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name                   string
		production, acceptTest bool
		want                   bool
	}{
		{"emits TrustedAsTestCertificate when PAA is test-only and service disallows test certs", false, false, true},
		{"does NOT emit TrustedAsTestCertificate when service acceptsTestCertificates is true", false, true, false},
		// setupDclService: a PAA fetched from the production DCL, test
		// certificates accepted (DeviceAttestationValidatorTest.ts:118-146), as the CD
		// is test-signed.
		{"does NOT emit TrustedAsTestCertificate when the PAA is a production cert", true, true, false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			f := davFixture(t)
			f.ctx.Store = davTestOnly(r.production, r.acceptTest)
			fd := davFinding(davPass(t, f), attestation.TrustedAsTestCertificate)
			if (fd != nil) != r.want || (fd != nil && fd.Level != attestation.LevelError) {
				t.Fatalf("finding %+v, want present=%v at level error", fd, r.want)
			}
		})
	}
	t.Run("runs revocation against a test-only PAA: a revoked DAC still throws CertificateRevoked", func(t *testing.T) {
		t.Parallel()
		f := davFixture(t)
		dac := davParse(t, f.data.DAC)
		f.ctx.Store = davRevocations{davTestOnly(false, false), map[string]bool{
			davKey(dac.AuthorityKeyId, davSerial(t, dac), davIssuerDN(dac)): true,
		}}
		davReject(t, f, attestation.CertificateRevoked, `The DAC is revoked`)
	})
}
