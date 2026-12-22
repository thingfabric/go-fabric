// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// respMax is RESP_MAX, the maximum length in bytes of AttestationElements
// and NOCSRElements, Matter Core §11.18.4.1 — matter.js
// OPERATIONAL_CREDENTIALS_RESP_MAX
// (packages/protocol/src/common/OperationalCredentialsTypes.ts:17-22 at
// effbe2151).
const respMax = 900

// cdFormatVersion is CD_FORMAT_VERSION, Matter Core §6.3.1
// (DeviceAttestationValidator.ts:29-30 at effbe2151).
const cdFormatVersion = 1

// Context is what [Validate] works with — matter.js
// DeviceAttestationValidator.Context (DAV:220-231).
type Context struct {
	// Challenge is the PASE session's attestation challenge.
	Challenge []byte
	// Store is the trust store. Required: nil is [ErrNoTrustStore].
	// [Unchecked] skips the PAA, chain and revocation checks
	// (dclCertificateService undefined), and the CD signature is
	// verified with the built-in signers only ([KnownCDSigner]: the CSA
	// keys and the Matter test CD signer; DAV:224-230).
	Store PAAStore
	// Clock is the current time a DAC past its notAfter is judged at (an
	// error finding, [CertificateExpired]); nil judges no certificate at
	// the current time. Go only, ahead of matter.js (review II,
	// R2-P6-par-1805, owner decision 193; see the package doc).
	Clock clock.Clock
}

// Data is the device's attestation data — matter.js DeviceAttestationData
// (DeviceAttestationValidator.ts:233-244 at effbe2151).
type Data struct {
	// DAC and PAI are the X.509 DER certificates of CertificateChainRequest.
	DAC, PAI []byte
	// Elements and Signature are the AttestationResponse fields.
	Elements, Signature []byte
	// Nonce is the AttestationRequest nonce we sent.
	Nonce []byte
	// VendorID and ProductID are the node's BasicInformation values, nil
	// when the device did not report them (DeviceAttestationValidator.ts:
	// 239-243 at effbe2151). An unreported value never matches the
	// Certification Declaration: it is the error finding
	// [CertificationDeclarationFieldMismatch].
	VendorID  *datatype.VendorID
	ProductID *uint16
}

// Result is a successful validation — matter.js ValidationResult
// (DAV:247-250).
type Result struct {
	// DACPublicKey is the DAC's key, which the CSR signature is checked with.
	DACPublicKey *ecdsa.PublicKey
	// Findings are the non-fatal findings, in the order they arose.
	Findings []Finding
	// TestPAA is true when the chain ends in a root the trust store holds
	// as not production ([PAA].Production false) — false without a store,
	// whose chain was not checked ([DclServiceUnavailable]).
	TestPAA bool
	// TestCDSigner is true when the Certification Declaration is signed by
	// the Matter test CD signer.
	//
	// Both are Go only: a store that accepts test certificates raises no
	// finding for either, and the test keys are public, so the commissioner
	// records the attested pair only when both are false (review II,
	// R2-P6-sec-1803, owner decision 214). The findings stay matter.js's.
	TestCDSigner bool
}

// ErrNoTrustStore is [Validate]'s error for a [Context] without a Store: a
// trust store that was never set is refused, not read as "check no
// chain" — that is [Unchecked], named.
var ErrNoTrustStore = errors.New("attestation: no trust store (Unchecked checks no chain)")

// Validate validates the device's attestation. Mirrors matter.js
// packages/protocol/src/certificate/DeviceAttestationValidator.ts:283-293
// at effbe2151 (validate): validateCollecting runs the checks, and a hard
// failure — an [*Error] — carries the findings collected before it in
// [Error].PrecedingFindings. [ErrNoTrustStore] is a Context without a
// Store. Any other error is the trust store's (a
// stored PAA that does not parse, a revocation lookup that fails), which
// the commissioner reports as a ValidationError finding, and carries none.
// ctx bounds the trust store's lookups; when it ends, Validate fails with
// its error — a lookup it cut short never passes as "trusted" or "not
// revoked".
func Validate(ctx context.Context, vc Context, data Data) (Result, error) {
	if vc.Store == nil {
		return Result{}, ErrNoTrustStore
	}
	var findings []Finding
	res, err := validateCollecting(ctx, vc, data, &findings)
	if err != nil {
		var ae *Error
		if errors.As(err, &ae) {
			ae.PrecedingFindings = append(ae.PrecedingFindings, findings...)
		}
		return Result{}, err
	}
	res.Findings = findings
	return res, nil
}

// validateCollecting is matter.js validateCollecting
// (DeviceAttestationValidator.ts:295-694 at effbe2151), check for check and
// in its order; each step cites the DAV lines it ports. findings collects
// the non-fatal findings, also those raised before a hard failure.
func validateCollecting(ctx context.Context, vc Context, data Data, findings *[]Finding) (Result, error) {
	// Step 1: parse the PAI, then the DAC, as the CHIP SDK checks the PAI
	// format first (DeviceAttestationValidator.ts:302-304 at effbe2151).
	pai, err := parsePeerCertificate(kindPAI, data.PAI)
	if err != nil {
		return Result{}, err
	}
	dac, err := parsePeerCertificate(kindDAC, data.DAC)
	if err != nil {
		return Result{}, err
	}
	// parseAttCert admits only an EC P-256 DAC key (the Dac constructor,
	// kinds/AttestationCertificates.ts:235-247 at effbe2151).
	dacPublicKey, err := P256Key(dac.x509)
	if err != nil {
		return Result{}, err
	}

	// === Local checks (always run, no DCL needed), DAV:306 ===

	// Step 4 (local part): DAC vendorId = PAI vendorId (DAV:308-314).
	if !sameID(dac.vendorID, pai.vendorID) {
		return Result{}, fail(VendorIDMismatch, fmt.Sprintf("DAC vendorId %s does not match PAI vendorId %s", idHex(dac.vendorID), idHex(pai.vendorID)))
	}

	// AttestationElements no longer than RESP_MAX, before they are decoded
	// (DeviceAttestationValidator.ts:316-321 at effbe2151).
	if len(data.Elements) > respMax {
		return Result{}, fail(AttestationElementsTooLong, fmt.Sprintf("Device returned attestation elements of %d bytes, more than RESP_MAX of %d", len(data.Elements), respMax))
	}

	// Step 6: the attestation elements decode and carry our nonce
	// (DAV:323-334).
	elements, err := decodeAttestationElements(data.Elements)
	if err != nil {
		return Result{}, &Error{Check: AttestationElementsUnparseable, Message: "Device returned attestation elements that cannot be decoded: " + err.Error(), Err: err}
	}
	if !bytes.Equal(elements.nonce, data.Nonce) {
		return Result{}, fail(AttestationNonceMismatch, "AttestationNonce in response does not match the nonce sent to the device")
	}

	// Step 7: the attestation signature over elements ‖ challenge verifies
	// with the DAC key (DAV:336-353); the signature is the raw r‖s.
	if !verifyRaw(dacPublicKey, slices.Concat(data.Elements, vc.Challenge), data.Signature) {
		return Result{}, fail(AttestationSignatureInvalid, "Attestation signature verification failed against DAC public key")
	}

	// The device's own certificates, stricter than matter.js: the DAC
	// carries a ProductID, a PAI ProductID is the DAC's, and the DAC has
	// not expired at the Context's clock. Each is an error finding, not a
	// hard failure, so the policy decides and the attested pair is
	// withheld (review II, R2-P6-par-1804, R2-P6-par-1805, owner decision
	// 193; ahead of matter.js).
	*findings = append(*findings, deviceCertificateFindings(vc.Clock, dac, pai)...)

	// === DCL-dependent checks (only with a store), DAV:355 ===

	// The store the checks below consult: nil for [Unchecked], which
	// stands for matter.js's validator without a DclCertificateService
	// (Validate refuses a nil Context.Store up front).
	store := vc.Store
	if isUnchecked(store) {
		store = nil
	}
	var paa *attCert
	testPAA := false
	if store == nil {
		// DAV:359-366 at effbe2151.
		*findings = append(*findings, Finding{
			Level: LevelWarning, Check: DclServiceUnavailable,
			Message: "DclCertificateService not available; skipping PAA trust store, chain, and revocation checks. " +
				"Register DclCertificateService in the environment for full attestation.",
		})
	} else {
		if paa, testPAA, err = checkChain(ctx, store, dac, pai, findings); err != nil {
			return Result{}, err
		}
	}

	// === Remaining local checks (CD validation), DAV:501 ===

	// Step 8: the Certification Declaration parses, a broken encoding rule
	// apart from a CD that cannot be decoded (DeviceAttestationValidator.ts
	// :153-173, :457 at effbe2151).
	cd, err := parseDeclaration(elements.declaration)
	if err != nil {
		var fe *cdFormatError
		if errors.As(err, &fe) {
			return Result{}, &Error{Check: CertificationDeclarationFormatInvalid, Message: "Certification Declaration breaks an encoding rule: " + fe.msg, Err: err}
		}
		return Result{}, &Error{Check: CertificationDeclarationUnparseable, Message: "Device returned a Certification Declaration that cannot be parsed: " + err.Error(), Err: err}
	}
	// Its signer is a known CD signer — the built-in ones, then what the
	// trust store knows — and its signature always verifies; the test
	// signer under a production-only policy is a recoverable error
	// (DeviceAttestationValidator.ts:503-533: lookup :507-510, unknown
	// signer :511-516, signature :517-524, test signer :525-533).
	cdSignerSkidHex := hex.EncodeToString(cd.signerSubjectKeyID)
	signer, ok := lookupCDSigner(ctx, store, cd.signerSubjectKeyID)
	if !ok {
		if err := ctx.Err(); err != nil {
			return Result{}, fmt.Errorf("attestation: CD signer lookup: %w", err)
		}
		return Result{}, fail(CdSignerUnknown, "CD signer SKID "+cdSignerSkidHex+" is not known to be a CD signer")
	}
	digest := sha256.Sum256(cd.signedData)
	if !ecdsa.VerifyASN1(signer.PublicKey, digest[:], cd.signature) {
		return Result{}, fail(CertificationDeclarationSignatureInvalid, "Certification Declaration signature verification failed")
	}
	if signer.IsTestSigner && store != nil && !store.AcceptsTestCertificates() {
		*findings = append(*findings, Finding{
			Level: LevelError, Check: TrustedAsTestCertificate,
			Message: "CD is signed by the Matter test CD signer " + cdSignerSkidHex + "; " +
				"the device presented a valid test attestation but production trust policy is in effect",
		})
	}

	// Step 9: the CD's fields (DeviceAttestationValidator.ts:535-683 at
	// effbe2151).
	if err := checkDeclaration(cd.content, signer.IsTestSigner, data, dac, pai, paa, findings); err != nil {
		return Result{}, err
	}

	// Step 10, firmware information: a TODO upstream (DAV:685-691), as is
	// the certificate_id check (DAV:576-577).
	return Result{DACPublicKey: dacPublicKey, TestPAA: testPAA, TestCDSigner: signer.IsTestSigner}, nil
}

// deviceCertificateFindings are the error findings on the device's own
// DAC and PAI that matter.js's validator does not raise: a DAC without a
// ProductID ([DacFormatInvalid]), a PAI ProductID that is not the DAC's
// ([CertificateChainInvalid]), and — with a clock — a DAC whose notAfter
// lies before now ([CertificateExpired]; a notAfter of 0 is none).
func deviceCertificateFindings(clk clock.Clock, dac, pai *attCert) []Finding {
	var out []Finding
	if dac.productID == nil {
		out = append(out, Finding{Level: LevelError, Check: DacFormatInvalid, Message: "DAC carries no ProductID"})
	} else if pai.productID != nil && *pai.productID != *dac.productID {
		out = append(out, Finding{
			Level: LevelError, Check: CertificateChainInvalid,
			Message: fmt.Sprintf("PAI productId %s does not match DAC productId %s", idHex(pai.productID), idHex(dac.productID)),
		})
	}
	if clk != nil && dac.notAfter != 0 {
		if now := clk.Now(); now.Unix()-matterEpochOffset > dac.notAfter {
			out = append(out, Finding{
				Level: LevelError, Check: CertificateExpired,
				Message: fmt.Sprintf("DAC notAfter (%d) is before the current time (%d)", dac.notAfter, now.Unix()-matterEpochOffset),
			})
		}
	}
	return out
}

// parsePAA parses the root the store returned for paiAkid; one that does
// not parse is not the peer's fault: a plain error (DAV:405). The CSA CD root
// signs CD signers and no PAI: a store that holds it as a PAA is answered,
// with an [Error], as one that holds no root for the PAI. matter.js has no
// such check; connectedhomeip has it at this place, right after its lookup
// (DefaultDeviceAttestationVerifier.cpp:625-630 at 043d5633, kPaaNotFound).
func parsePAA(meta PAA, paiAkid []byte) (*attCert, error) {
	paa, err := parseAttCert(meta.DER, kindPAA, false)
	if err != nil {
		return nil, fmt.Errorf("attestation: trust store PAA: %w", err)
	}
	if isCSACDRoot(paa.x509) {
		return nil, fail(PaaNotTrusted, "PAA in the trust store is the root of the CD signers, which issues no PAI (authority key identifier "+hex.EncodeToString(paiAkid)+")")
	}
	return paa, nil
}

// checkChain is the store branch, DAV:367-499: the PAA, the chain, the
// validity at the DAC's notBefore, the PAA vendor id, revocation. It
// returns the PAA and whether the store holds it as not production.
func checkChain(ctx context.Context, store PAAStore, dac, pai *attCert, findings *[]Finding) (*attCert, bool, error) {
	// Step 2: the PAA by the PAI's authority key identifier, test roots
	// considered (DAV:368-376).
	paiAkid := pai.x509.AuthorityKeyId
	meta, ok := store.PAA(ctx, paiAkid)
	if !ok {
		if err := ctx.Err(); err != nil {
			return nil, false, fmt.Errorf("attestation: PAA lookup: %w", err)
		}
		return nil, false, fail(PaaNotTrusted, "PAA not found in trust store for authority key identifier "+hex.EncodeToString(paiAkid))
	}
	paa, err := parsePAA(meta, paiAkid)
	if err != nil {
		return nil, false, err
	}
	// A test root under a production policy (DAV:378-386).
	if !meta.Production && !store.AcceptsTestCertificates() {
		*findings = append(*findings, Finding{
			Level: LevelError, Check: TrustedAsTestCertificate,
			Message: "PAA " + hex.EncodeToString(paiAkid) + " is a test/development certificate; " +
				"device presented a valid test attestation but production trust policy is in effect",
		})
	}
	// Step 2b: the root fetched after the DAC's notBefore (DAV:388-401).
	if !meta.FetchedAt.IsZero() {
		dacNotBefore := time.Unix(dac.notBefore+matterEpochOffset, 0)
		if meta.FetchedAt.After(dacNotBefore) {
			*findings = append(*findings, Finding{
				Level: LevelInfo, Check: PaaTrustStoreTimeMismatch,
				Message: "PAA was fetched at " + meta.FetchedAt.UTC().Format(time.RFC3339) +
					" which is after DAC notBefore " + dacNotBefore.UTC().Format(time.RFC3339) +
					"; cannot confirm PAA was in DCL when DAC was issued",
			})
		}
	}

	// Step 3: the chain's signatures (DAV:403-438).
	// The PAA key is read inside matter.js's try (DAV:407-414), so a key
	// it cannot use fails the chain as the signature does. The key and the
	// signature are EC P-256 or, with PQC Phase 1, ML-DSA (pqc.go).
	paaAlgorithm, err := KeyAlgorithmOf(paa.x509)
	if err == nil {
		err = VerifyIssuedBy(pai.x509, paa.x509)
	}
	if err != nil {
		return nil, false, fail(CertificateChainInvalid, "PAI signature verification failed: "+err.Error())
	}
	// Reading the PAI key apart from the DAC check (DAV:416-421).
	paiAlgorithm, err := KeyAlgorithmOf(pai.x509)
	if err != nil {
		return nil, false, &Error{Check: CertificateUnparseable, Message: "Device returned a PAI whose public key cannot be read: " + err.Error(), Err: err}
	}
	// mayIssue (DAV:423-429; kinds/CertificateSignature.ts:46-54 at
	// effbe2151): a PAI key no stronger than its PAA's.
	if !MayIssue(paaAlgorithm, paiAlgorithm) {
		return nil, false, fail(CertificateChainInvalid, fmt.Sprintf("PAI key algorithm %s is stronger than the %s of its PAA", paiAlgorithm, paaAlgorithm))
	}
	// The DAC's signature by the PAI (DAV:431-438).
	if err := VerifyIssuedBy(dac.x509, pai.x509); err != nil {
		return nil, false, fail(CertificateChainInvalid, "DAC signature verification failed: "+err.Error())
	}

	// Step 3b: validity at the DAC's notBefore; notAfter 0 is none
	// (DAV:440-466).
	nb := dac.notBefore
	switch {
	case nb < pai.notBefore:
		return nil, false, fail(CertificateExpired, fmt.Sprintf("DAC notBefore (%d) is before PAI notBefore (%d)", nb, pai.notBefore))
	case pai.notAfter != 0 && nb > pai.notAfter:
		return nil, false, fail(CertificateExpired, fmt.Sprintf("DAC notBefore (%d) is after PAI notAfter (%d)", nb, pai.notAfter))
	case nb < paa.notBefore:
		return nil, false, fail(CertificateExpired, fmt.Sprintf("DAC notBefore (%d) is before PAA notBefore (%d)", nb, paa.notBefore))
	case paa.notAfter != 0 && nb > paa.notAfter:
		return nil, false, fail(CertificateExpired, fmt.Sprintf("DAC notBefore (%d) is after PAA notAfter (%d)", nb, paa.notAfter))
	}

	// Step 4 (DCL part): a PAA vendor id, when present, is the PAI's
	// (DAV:468-475).
	if paa.vendorID != nil && !sameID(paa.vendorID, pai.vendorID) {
		return nil, false, fail(VendorIDMismatch, fmt.Sprintf("PAA vendorId %s does not match PAI vendorId %s", idHex(paa.vendorID), idHex(pai.vendorID)))
	}

	// Step 5: revocation of the DAC, then the PAI, keyed by (AKID, serial,
	// issuer DN) (DAV:477-498). A store with no revocation information
	// says so by embedding NoRevocationCheck. "Not revoked" counts only
	// from a lookup ctx did not end, whatever the store answered (E7).
	revoked, err := store.IsRevoked(ctx, dac.x509.AuthorityKeyId, serialBytes(dac.x509.SerialNumber), strings.ToUpper(hex.EncodeToString(dac.x509.RawIssuer)))
	if err == nil && !revoked {
		err = ctx.Err()
	}
	if err != nil {
		return nil, false, fmt.Errorf("attestation: revocation check: %w", err)
	}
	if revoked {
		return nil, false, fail(CertificateRevoked, "Device Attestation Certificate has been revoked")
	}
	revoked, err = store.IsRevoked(ctx, paiAkid, serialBytes(pai.x509.SerialNumber), strings.ToUpper(hex.EncodeToString(pai.x509.RawIssuer)))
	if err == nil && !revoked {
		err = ctx.Err()
	}
	if err != nil {
		return nil, false, fmt.Errorf("attestation: revocation check: %w", err)
	}
	if revoked {
		return nil, false, fail(CertificateRevoked, "Product Attestation Intermediate certificate has been revoked")
	}
	return paa, !meta.Production, nil
}

// checkDeclaration is Step 9, the CD's fields (DeviceAttestationValidator.ts
// :535-683 at effbe2151).
func checkDeclaration(cd cdContent, testSigner bool, data Data, dac, pai, paa *attCert, findings *[]Finding) error {
	// format_version is 1 (Matter Core §6.3.1); a reserved
	// certification_type is refused as CHIP does, though the specification
	// only marks it reserved; an official CD is not the test signer's —
	// §6.3.1 allows a test-signed CD of type test, CHIP also provisional
	// (DeviceAttestationValidator.ts:538-560 at effbe2151).
	if cd.formatVersion != cdFormatVersion {
		return fail(CertificationDeclarationFormatInvalid, fmt.Sprintf("CD format_version %d is not %d", cd.formatVersion, cdFormatVersion))
	}
	if cd.certificationType > CertificationOfficial {
		return fail(CertificationDeclarationFormatInvalid, fmt.Sprintf("CD certification_type %d is a reserved value", cd.certificationType))
	}
	if cd.certificationType == CertificationOfficial && testSigner {
		return fail(OfficialCdSignedByTestSigner, "CD with certification_type=2 (official) is signed by the Matter test CD signer")
	}

	// certification_type: provisional is a warning, test an info
	// (DeviceAttestationValidator.ts:562-574 at effbe2151).
	switch cd.certificationType {
	case CertificationProvisional:
		*findings = append(*findings, Finding{Level: LevelWarning, Check: CertificationTypeProvisional, Message: "Certification Declaration has certification_type=1 (provisional)"})
	case CertificationTest:
		*findings = append(*findings, Finding{Level: LevelInfo, Check: CertificationTypeTest, Message: "Certification Declaration has certification_type=0 (test)"})
	case CertificationOfficial:
	}

	// vendor_id SHALL match BasicInformation VendorID, and
	// product_id_array SHALL contain BasicInformation ProductID: an error
	// finding each, not a hard failure, also when the device did not
	// report the value, so the policy decides and the checks after them
	// still run. Mirrors matter.js
	// packages/protocol/src/certificate/DeviceAttestationValidator.ts:
	// 579-595 at effbe2151 (validateCollecting).
	if data.VendorID == nil || cd.vendorID != *data.VendorID {
		*findings = append(*findings, Finding{
			Level: LevelError, Check: CertificationDeclarationFieldMismatch,
			Message: fmt.Sprintf("CD vendor_id %s does not match BasicInformation VendorID %s", idHex(&cd.vendorID), basicInformationValue(data.VendorID)),
		})
	}
	if data.ProductID == nil || !slices.Contains(cd.productIDs, *data.ProductID) {
		*findings = append(*findings, Finding{
			Level: LevelError, Check: CertificationDeclarationFieldMismatch,
			Message: fmt.Sprintf("CD product_id_array %s does not contain BasicInformation ProductID %s", idList(cd.productIDs), basicInformationValue(data.ProductID)),
		})
	}
	// Both or neither of dac_origin_vendor_id and dac_origin_product_id
	// (DAV:597-605).
	hasOriginVID, hasOriginPID := cd.dacOriginVendorID != nil, cd.dacOriginProductID != nil
	if hasOriginVID != hasOriginPID {
		return fail(CertificationDeclarationFieldMismatch, "CD has only one of dac_origin_vendor_id and dac_origin_product_id")
	}
	if hasOriginVID {
		// Both: against the dac_origin values (DAV:607-634).
		switch {
		case !sameID(dac.vendorID, cd.dacOriginVendorID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("DAC vendorId %s does not match CD dac_origin_vendor_id %s", idHex(dac.vendorID), idHex(cd.dacOriginVendorID)))
		case !sameID(pai.vendorID, cd.dacOriginVendorID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("PAI vendorId %s does not match CD dac_origin_vendor_id %s", idHex(pai.vendorID), idHex(cd.dacOriginVendorID)))
		case dac.productID != nil && *dac.productID != *cd.dacOriginProductID:
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("DAC productId %s does not match CD dac_origin_product_id %s", idHex(dac.productID), idHex(cd.dacOriginProductID)))
		case pai.productID != nil && *pai.productID != *cd.dacOriginProductID:
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("PAI productId %s does not match CD dac_origin_product_id %s", idHex(pai.productID), idHex(cd.dacOriginProductID)))
		}
	} else {
		// Neither: against vendor_id and product_id_array (DAV:635-662).
		switch {
		case !sameID(dac.vendorID, &cd.vendorID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("DAC vendorId %s does not match CD vendor_id %s", idHex(dac.vendorID), idHex(&cd.vendorID)))
		case !sameID(pai.vendorID, &cd.vendorID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("PAI vendorId %s does not match CD vendor_id %s", idHex(pai.vendorID), idHex(&cd.vendorID)))
		case dac.productID != nil && !slices.Contains(cd.productIDs, *dac.productID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("DAC productId %s not found in CD product_id_array %s", idHex(dac.productID), idList(cd.productIDs)))
		case pai.productID != nil && !slices.Contains(cd.productIDs, *pai.productID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("PAI productId %s not found in CD product_id_array %s", idHex(pai.productID), idList(cd.productIDs)))
		}
	}

	// authorized_paa_list, which needs the PAA (DAV:665-683).
	if cd.authorizedPAAList != nil {
		if paa != nil {
			ski := paa.x509.SubjectKeyId
			if !slices.ContainsFunc(cd.authorizedPAAList, func(e []byte) bool { return bytes.Equal(e, ski) }) {
				return fail(CertificationDeclarationFieldMismatch, "PAA subject key identifier not in CD authorized_paa_list")
			}
		} else {
			*findings = append(*findings, Finding{Level: LevelWarning, Check: DclServiceUnavailable, Message: "CD has authorized_paa_list but cannot verify without DCL service"})
		}
	}
	return nil
}

// parsePeerCertificate is DeviceAttestationValidator.ts:175-209 at
// effbe2151: an empty certificate, or one that does not parse, is
// CertificateUnparseable; one that parses but breaks its profile is
// DacFormatInvalid or PaiFormatInvalid.
func parsePeerCertificate(kind certKind, der []byte) (*attCert, error) {
	if len(der) == 0 {
		return nil, fail(CertificateUnparseable, "Device returned an empty "+kind.String()+" certificate")
	}
	c, err := parseAttCert(der, kind, false)
	switch {
	case err == nil:
		return c, nil
	case isProfileError(err):
		check := PaiFormatInvalid
		if kind == kindDAC {
			check = DacFormatInvalid
		}
		return nil, &Error{Check: check, Message: fmt.Sprintf("Device returned a %s certificate that violates the %s profile: %v", kind, kind, err), Err: err}
	default:
		return nil, &Error{Check: CertificateUnparseable, Message: "Device returned a " + kind.String() + " certificate that cannot be parsed: " + err.Error(), Err: err}
	}
}

// verifyRaw verifies a raw 64-byte r‖s ECDSA signature over SHA-256 of
// msg — matter.js crypto.verifyEcdsa with an EcdsaSignature in its
// default (IEEE P1363) form.
func verifyRaw(key *ecdsa.PublicKey, msg, sig []byte) bool {
	if len(sig) != 64 {
		return false
	}
	digest := sha256.Sum256(msg)
	return ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

// sameID compares two optional ids as matter.js's !== on numbers or
// undefined does.
func sameID[T ~uint16](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// idHex is DAV:211-213.
func idHex[T ~uint16](id *T) string {
	if id == nil {
		return "undefined"
	}
	return fmt.Sprintf("0x%04X", *id)
}

// basicInformationValue is DeviceAttestationValidator.ts:215-217 at
// effbe2151: a BasicInformation value the device did not report is named
// as such.
func basicInformationValue[T ~uint16](id *T) string {
	if id == nil {
		return "(not reported by the device)"
	}
	return idHex(id)
}

func idList(ids []uint16) string {
	parts := make([]string, len(ids))
	for i := range ids {
		parts[i] = idHex(&ids[i])
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// serialBytes is the certificate's serialNumber as matter.js keeps it: the
// DER INTEGER content (Certificate.ts:709 at effbe2151), mattercert.SerialNumberContent.
func serialBytes(n *big.Int) []byte { return mattercert.SerialNumberContent(n) }
