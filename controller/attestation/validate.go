// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/certificate/DeviceAttestationValidator.ts (matter.js) — pin lifts are followed function by function.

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
	"thingfabric.dev/go-fabric/internal/attestcert"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// respMax is RESP_MAX, by which Matter Core §11.18.4.1 bounds the two TLV
// structures a device signs with its DAC — matter.js
// OPERATIONAL_CREDENTIALS_RESP_MAX
// (packages/protocol/src/common/OperationalCredentialsTypes.ts:17-22 at
// 2fc8945be).
const respMax = 900

// cdFormatVersion is CD_FORMAT_VERSION, Matter Core §6.3.1
// (DeviceAttestationValidator.ts:29-30 at 2fc8945be).
const cdFormatVersion = 1

// Context is what [Validate] works with — matter.js
// DeviceAttestationValidator.Context (DAV:220-231).
type Context struct {
	// Challenge is the PASE session's attestation challenge.
	Challenge []byte
	// Store is the trust store. Required: nil is [ErrNoTrustStore].
	// [Unchecked] skips the PAA, chain and revocation checks
	// (dclCertificateService undefined) and leaves only the built-in signers
	// for the CD ([KnownCDSigner]; DeviceAttestationValidator.ts:224-230).
	Store PAAStore
	// Clock is the current time a DAC past its notAfter is judged at (an
	// error finding, [CertificateExpired]); nil judges no certificate at
	// the current time. Go only, ahead of matter.js (see the package doc).
	Clock clock.Clock
}

// Data is the device's attestation data — matter.js DeviceAttestationData
// (DeviceAttestationValidator.ts:233-244 at 2fc8945be).
type Data struct {
	// DAC and PAI are the X.509 DER certificates of CertificateChainRequest.
	DAC, PAI []byte
	// Elements and Signature are the AttestationResponse fields.
	Elements, Signature []byte
	// Nonce is the AttestationRequest nonce we sent.
	Nonce []byte
	// VendorID and ProductID are the node's BasicInformation values, nil
	// when the device did not report them (DeviceAttestationValidator.ts:
	// 239-243 at 2fc8945be). An unreported value never matches the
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
	// TestCDSigner is true when the CD has the test signer's signature.
	//
	// Both are Go only: a store that accepts test certificates raises no
	// finding for either, and the test keys are public, so the commissioner
	// records the attested pair only when both are false. The findings stay
	// matter.js's.
	TestCDSigner bool
}

// ErrNoTrustStore is [Validate]'s error for a [Context] without a Store: a
// trust store that was never set is refused, not read as "check no
// chain" — that is [Unchecked], named.
var ErrNoTrustStore = errors.New("attestation: no trust store (Unchecked checks no chain)")

// Validate validates the device's attestation. Mirrors matter.js
// packages/protocol/src/certificate/DeviceAttestationValidator.ts:283-293
// at 2fc8945be (validate): validateCollecting runs the checks, and a hard
// failure — an [*Error] — carries the findings collected before it in
// [Error].PrecedingFindings. [ErrNoTrustStore] is a Context without a
// Store. Any other error is the trust store's (a
// stored PAA that does not parse, a revocation lookup that fails), which
// the commissioner reports as a ValidationError finding, and carries none.
// ctx bounds the trust store's lookups; when it ends, Validate fails with
// its error — a lookup it cut short never passes as "trusted" or "not
// revoked".
func Validate(ctx context.Context, vc Context, data Data) (Result, error) {
	if t, ok := vc.Store.(*TrustStore); vc.Store == nil || ok && t == nil {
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
	// Step 1: the certificates. With both malformed the error is the PAI's, as
	// from chip (DeviceAttestationValidator.ts:302-304 at 2fc8945be).
	pai, err := parsePeerCertificate(attestcert.KindPAI, data.PAI)
	if err != nil {
		return Result{}, err
	}
	dac, err := parsePeerCertificate(attestcert.KindDAC, data.DAC)
	if err != nil {
		return Result{}, err
	}
	// attestcert.Parse admits only an EC P-256 DAC key (the Dac constructor,
	// kinds/AttestationCertificates.ts:235-247 at 2fc8945be).
	dacPublicKey, err := P256Key(dac.X509)
	if err != nil {
		return Result{}, err
	}

	// == The response itself, with or without a store (DeviceAttestationValidator.ts:306) ===

	// Step 4 (local part): DAC vendorId = PAI vendorId (DAV:308-314).
	if !sameID(dac.VendorID, pai.VendorID) {
		return Result{}, fail(VendorIDMismatch, fmt.Sprintf("the DAC is for vendor %s, its PAI for %s", idHex(dac.VendorID), idHex(pai.VendorID)))
	}

	// AttestationElements no longer than RESP_MAX, before they are decoded
	// (DeviceAttestationValidator.ts:316-321 at 2fc8945be).
	if len(data.Elements) > respMax {
		return Result{}, fail(AttestationElementsTooLong, fmt.Sprintf("AttestationElements is too long: %d bytes, RESP_MAX is %d", len(data.Elements), respMax))
	}

	// Step 6: the attestation elements decode and carry our nonce
	// (DAV:323-334).
	elements, err := decodeAttestationElements(data.Elements)
	if err != nil {
		return Result{}, &Error{Check: AttestationElementsUnparseable, Message: "AttestationElements does not decode: " + err.Error(), Err: err}
	}
	if !bytes.Equal(elements.nonce, data.Nonce) {
		return Result{}, fail(AttestationNonceMismatch, "the device answered another AttestationNonce than this one")
	}

	// Step 7: the attestation signature over elements ‖ challenge verifies
	// with the DAC key (DAV:336-353); the signature is the raw r‖s.
	if !verifyRaw(dacPublicKey, slices.Concat(data.Elements, vc.Challenge), data.Signature) {
		return Result{}, fail(AttestationSignatureInvalid, "the DAC's key did not sign this AttestationResponse")
	}

	// The device's own certificates, stricter than matter.js: the DAC
	// carries a ProductID, a PAI ProductID is the DAC's, and the DAC has
	// not expired at the Context's clock. Each is an error finding, not a
	// hard failure, so the policy decides and the attested pair is
	// withheld (ahead of matter.js).
	*findings = append(*findings, deviceCertificateFindings(vc.Clock, dac, pai)...)

	// === DCL-dependent checks (only with a store), DAV:355 ===

	// The store the checks below consult: nil for [Unchecked], which
	// stands for matter.js's validator without a DclCertificateService
	// (Validate refuses a nil Context.Store up front).
	store := vc.Store
	if isUnchecked(store) {
		store = nil
	}
	var paa *attestcert.Cert
	testPAA := false
	if store == nil {
		// DAV:359-366 at 2fc8945be.
		*findings = append(*findings, Finding{
			Level: LevelWarning, Check: DclServiceUnavailable,
			Message: "Without a trust store the root, the chain and the revocation are not checked. " +
				"A full check needs a Store.",
		})
	} else {
		if paa, testPAA, err = checkChain(ctx, store, dac, pai, findings); err != nil {
			return Result{}, err
		}
	}

	// === Remaining local checks (CD validation), DAV:501 ===

	// Step 8: the Certification Declaration decodes, and has the form it must
	// have; each has a check of its own
	// (DeviceAttestationValidator.ts:153-173,
	// DeviceAttestationValidator.ts:504 at 2fc8945be).
	cd, err := parseDeclaration(elements.declaration)
	if err != nil {
		var fe *cdFormatError
		if errors.As(err, &fe) {
			return Result{}, &Error{Check: CertificationDeclarationFormatInvalid, Message: "The Certification Declaration is not encoded as it has to be: " + fe.msg, Err: err}
		}
		return Result{}, &Error{Check: CertificationDeclarationUnparseable, Message: "The Certification Declaration does not parse: " + err.Error(), Err: err}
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
		return Result{}, fail(CdSignerUnknown, "The CD is signed by key "+cdSignerSkidHex+", which no trusted source names as a CD signer")
	}
	digest := sha256.Sum256(cd.signedData)
	if !ecdsa.VerifyASN1(signer.PublicKey, digest[:], cd.signature) {
		return Result{}, fail(CertificationDeclarationSignatureInvalid, "Certification Declaration signature verification failed")
	}
	if signer.IsTestSigner && store != nil && !store.AcceptsTestCertificates() {
		*findings = append(*findings, Finding{
			Level: LevelError, Check: TrustedAsTestCertificate,
			Message: "The CD has the test signer's signature (" + cdSignerSkidHex + "): " +
				"good for test devices, which this trust store does not take",
		})
	}

	// Step 9: the CD's fields (DeviceAttestationValidator.ts:535-683 at
	// 2fc8945be).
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
func deviceCertificateFindings(clk clock.Clock, dac, pai *attestcert.Cert) []Finding {
	var out []Finding
	if dac.ProductID == nil {
		out = append(out, Finding{Level: LevelError, Check: DacFormatInvalid, Message: "DAC carries no ProductID"})
	} else if pai.ProductID != nil && *pai.ProductID != *dac.ProductID {
		out = append(out, Finding{
			Level: LevelError, Check: CertificateChainInvalid,
			Message: fmt.Sprintf("PAI productId %s does not match DAC productId %s", idHex(pai.ProductID), idHex(dac.ProductID)),
		})
	}
	if clk != nil && dac.NotAfter != 0 {
		if now := clk.Now(); now.Unix()-attestcert.MatterEpochOffset > dac.NotAfter {
			out = append(out, Finding{
				Level: LevelError, Check: CertificateExpired,
				Message: fmt.Sprintf("DAC notAfter (%d) is before the current time (%d)", dac.NotAfter, now.Unix()-attestcert.MatterEpochOffset),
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
func parsePAA(meta PAA, paiAkid []byte) (*attestcert.Cert, error) {
	paa, err := attestcert.Parse(meta.DER, attestcert.KindPAA, false)
	if err != nil {
		return nil, fmt.Errorf("attestation: trust store PAA: %w", err)
	}
	if isCSACDRoot(paa.X509) {
		return nil, fail(PaaNotTrusted, "PAA in the trust store is the root of the CD signers, which issues no PAI (authority key identifier "+hex.EncodeToString(paiAkid)+")")
	}
	return paa, nil
}

// unknownPAA is the refusal of a chain whose root the store does not have. It
// names why the store may only lack it ([PAA].Outdated), as text alone: the cause
// may wrap the end of a context that is not the validation's.
func unknownPAA(missing PAA, paiAkid []byte) error {
	msg := "The trust store has no PAA with the PAI's authority key identifier " + hex.EncodeToString(paiAkid)
	if missing.Outdated != nil {
		msg += "; its last update was not complete, so it may lack a root added recently: " + missing.Outdated.Error()
	}
	return fail(PaaNotTrusted, msg)
}

// checkChain is the store branch, DAV:367-499: the PAA, the chain, the
// validity at the DAC's notBefore, the PAA vendor id, revocation. It
// returns the PAA and whether the store holds it as not production.
func checkChain(ctx context.Context, store PAAStore, dac, pai *attestcert.Cert, findings *[]Finding) (*attestcert.Cert, bool, error) {
	// Step 2: the PAA by the PAI's authority key identifier, test roots
	// considered (DAV:368-376).
	paiAkid := pai.X509.AuthorityKeyId
	meta, ok := store.PAA(ctx, paiAkid)
	if !ok {
		if err := ctx.Err(); err != nil {
			return nil, false, fmt.Errorf("attestation: PAA lookup: %w", err)
		}
		return nil, false, unknownPAA(meta, paiAkid)
	}
	if meta.withdrawn() {
		return nil, false, fail(PaaNotTrusted, "The PAA with the PAI's authority key identifier "+hex.EncodeToString(paiAkid)+
			" is withdrawn: the ledger was found to list it no more at "+meta.WithdrawnAt.UTC().Format(time.RFC3339))
	}
	paa, err := parsePAA(meta, paiAkid)
	if err != nil {
		return nil, false, err
	}
	// A test root under a production policy (DAV:378-386).
	if !meta.Production && !store.AcceptsTestCertificates() {
		*findings = append(*findings, Finding{
			Level: LevelError, Check: TrustedAsTestCertificate,
			Message: "The root " + hex.EncodeToString(paiAkid) + " is one for tests: " +
				"good for test devices, which this trust store does not take",
		})
	}
	// Step 2b: the root fetched after the DAC's notBefore (DAV:388-401).
	if !meta.FetchedAt.IsZero() {
		dacNotBefore := time.Unix(dac.NotBefore+attestcert.MatterEpochOffset, 0)
		if meta.FetchedAt.After(dacNotBefore) {
			*findings = append(*findings, Finding{
				Level: LevelInfo, Check: PaaTrustStoreTimeMismatch,
				Message: "The PAA came into the trust store at " + meta.FetchedAt.UTC().Format(time.RFC3339) +
					", later than the DAC's notBefore, " + dacNotBefore.UTC().Format(time.RFC3339) +
					"; whether the ledger had it when the DAC was issued is unknown",
			})
		}
	}

	// Step 3: the chain's signatures (DAV:403-438).
	// The PAA key is read inside matter.js's try (DAV:407-414), so a key
	// it cannot use fails the chain as the signature does. The key and the
	// signature are EC P-256 or, with PQC Phase 1, ML-DSA (pqc.go).
	paaAlgorithm, err := KeyAlgorithmOf(paa.X509)
	if err == nil {
		err = VerifyIssuedBy(pai.X509, paa.X509)
	}
	if err != nil {
		return nil, false, fail(CertificateChainInvalid, "PAI signature verification failed: "+err.Error())
	}
	// Reading the PAI key apart from the DAC check (DAV:416-421).
	paiAlgorithm, err := KeyAlgorithmOf(pai.X509)
	if err != nil {
		return nil, false, &Error{Check: CertificateUnparseable, Message: "The PAI's public key does not parse: " + err.Error(), Err: err}
	}
	// mayIssue (DAV:423-429; kinds/CertificateSignature.ts:46-54 at
	// 2fc8945be): a PAI key no stronger than its PAA's.
	if !MayIssue(paaAlgorithm, paiAlgorithm) {
		return nil, false, fail(CertificateChainInvalid, fmt.Sprintf("The PAI has a %s key, more than the %s key above it can vouch for", paiAlgorithm, paaAlgorithm))
	}
	// The DAC's signature by the PAI (DAV:431-438).
	if err := VerifyIssuedBy(dac.X509, pai.X509); err != nil {
		return nil, false, fail(CertificateChainInvalid, "DAC signature verification failed: "+err.Error())
	}

	// Step 3b: validity at the DAC's notBefore; notAfter 0 is none
	// (DAV:440-466).
	nb := dac.NotBefore
	switch {
	case nb < pai.NotBefore:
		return nil, false, fail(CertificateExpired, fmt.Sprintf("The DAC begins (%d) earlier than its PAI (%d)", nb, pai.NotBefore))
	case pai.NotAfter != 0 && nb > pai.NotAfter:
		return nil, false, fail(CertificateExpired, fmt.Sprintf("The DAC begins (%d) when its PAI has ended (%d)", nb, pai.NotAfter))
	case nb < paa.NotBefore:
		return nil, false, fail(CertificateExpired, fmt.Sprintf("The DAC begins (%d) earlier than its PAA (%d)", nb, paa.NotBefore))
	case paa.NotAfter != 0 && nb > paa.NotAfter:
		return nil, false, fail(CertificateExpired, fmt.Sprintf("The DAC begins (%d) when its PAA has ended (%d)", nb, paa.NotAfter))
	}

	// Step 4 (DCL part): a PAA vendor id, when present, is the PAI's
	// (DAV:468-475).
	if paa.VendorID != nil && !sameID(paa.VendorID, pai.VendorID) {
		return nil, false, fail(VendorIDMismatch, fmt.Sprintf("The PAA is for vendor %s alone, the PAI for %s", idHex(paa.VendorID), idHex(pai.VendorID)))
	}

	// Step 5: revocation of the DAC, then the PAI, keyed by (AKID, serial,
	// issuer DN) (DAV:477-498). A store with no revocation information
	// says so by embedding NoRevocationCheck. "Not revoked" counts only
	// from a lookup ctx did not end, whatever the store answered.
	revoked, err := store.IsRevoked(ctx, dac.X509.AuthorityKeyId, serialBytes(dac.X509.SerialNumber), dac.X509.RawIssuer)
	if err == nil && !revoked {
		err = ctx.Err()
	}
	if err != nil {
		return nil, false, fmt.Errorf("attestation: revocation check: %w", err)
	}
	if revoked {
		return nil, false, fail(CertificateRevoked, "The DAC is revoked")
	}
	revoked, err = store.IsRevoked(ctx, paiAkid, serialBytes(pai.X509.SerialNumber), pai.X509.RawIssuer)
	if err == nil && !revoked {
		err = ctx.Err()
	}
	if err != nil {
		return nil, false, fmt.Errorf("attestation: revocation check: %w", err)
	}
	if revoked {
		return nil, false, fail(CertificateRevoked, "The PAI is revoked")
	}
	return paa, !meta.Production, nil
}

// checkDeclaration is Step 9, the CD's fields (DeviceAttestationValidator.ts
// :535-683 at 2fc8945be).
func checkDeclaration(cd cdContent, testSigner bool, data Data, dac, pai, paa *attestcert.Cert, findings *[]Finding) error {
	// Three refusals before the ids are looked at: a format_version other than
	// 1 (Matter Core §6.3.1); a certification_type without a meaning, where
	// the specification asks for no refusal and chip has one; and an official
	// CD by the test signer. §6.3.1 lets that signer sign type test only;
	// provisional passes, as in chip (DeviceAttestationValidator.ts:538-560 at
	// 2fc8945be).
	if cd.formatVersion != cdFormatVersion {
		return fail(CertificationDeclarationFormatInvalid, fmt.Sprintf("CD format_version %d is not %d", cd.formatVersion, cdFormatVersion))
	}
	if cd.certificationType > CertificationOfficial {
		return fail(CertificationDeclarationFormatInvalid, fmt.Sprintf("The CD's certification_type %d is reserved", cd.certificationType))
	}
	if cd.certificationType == CertificationOfficial && testSigner {
		return fail(OfficialCdSignedByTestSigner, "The CD is an official one (certification_type 2) with the test signer's signature")
	}

	// certification_type: provisional is a warning, test an info
	// (DeviceAttestationValidator.ts:562-574 at 2fc8945be).
	switch cd.certificationType {
	case CertificationProvisional:
		*findings = append(*findings, Finding{Level: LevelWarning, Check: CertificationTypeProvisional, Message: "Certification Declaration has certification_type=1 (provisional)"})
	case CertificationTest:
		*findings = append(*findings, Finding{Level: LevelInfo, Check: CertificationTypeTest, Message: "Certification Declaration has certification_type=0 (test)"})
	case CertificationOfficial:
	}

	// The declaration's vendor id is held against BasicInformation's
	// VendorID and its list of product ids against the ProductID (Core
	// §6.2.3.1): an error finding each, not a hard failure, also when the device did not
	// report the value, so the policy decides and the checks after them
	// still run. Mirrors matter.js
	// packages/protocol/src/certificate/DeviceAttestationValidator.ts:
	// 579-595 at 2fc8945be (validateCollecting).
	if data.VendorID == nil || cd.vendorID != *data.VendorID {
		*findings = append(*findings, Finding{
			Level: LevelError, Check: CertificationDeclarationFieldMismatch,
			Message: fmt.Sprintf("The CD is for vendor_id %s, BasicInformation has VendorID %s", idHex(&cd.vendorID), basicInformationValue(data.VendorID)),
		})
	}
	if data.ProductID == nil || !slices.Contains(cd.productIDs, *data.ProductID) {
		*findings = append(*findings, Finding{
			Level: LevelError, Check: CertificationDeclarationFieldMismatch,
			Message: fmt.Sprintf("The CD's product_id_array is %s, without BasicInformation's ProductID %s", idList(cd.productIDs), basicInformationValue(data.ProductID)),
		})
	}
	// dac_origin_vendor_id and dac_origin_product_id belong together
	// (DeviceAttestationValidator.ts:597-605).
	hasOriginVID, hasOriginPID := cd.dacOriginVendorID != nil, cd.dacOriginProductID != nil
	if hasOriginVID != hasOriginPID {
		return fail(CertificationDeclarationFieldMismatch, "Of dac_origin_vendor_id and dac_origin_product_id the CD has one alone")
	}
	if hasOriginVID {
		// Both: against the dac_origin values (DAV:607-634).
		switch {
		case !sameID(dac.VendorID, cd.dacOriginVendorID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("The DAC is for vendor %s, the CD's dac_origin_vendor_id is %s", idHex(dac.VendorID), idHex(cd.dacOriginVendorID)))
		case !sameID(pai.VendorID, cd.dacOriginVendorID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("The PAI is for vendor %s, the CD's dac_origin_vendor_id is %s", idHex(pai.VendorID), idHex(cd.dacOriginVendorID)))
		case dac.ProductID != nil && *dac.ProductID != *cd.dacOriginProductID:
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("The DAC is for product %s, the CD's dac_origin_product_id is %s", idHex(dac.ProductID), idHex(cd.dacOriginProductID)))
		case pai.ProductID != nil && *pai.ProductID != *cd.dacOriginProductID:
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("The PAI is for product %s, the CD's dac_origin_product_id is %s", idHex(pai.ProductID), idHex(cd.dacOriginProductID)))
		}
	} else {
		// Neither: against vendor_id and product_id_array (DAV:635-662).
		switch {
		case !sameID(dac.VendorID, &cd.vendorID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("The DAC is for vendor %s, the CD's vendor_id is %s", idHex(dac.VendorID), idHex(&cd.vendorID)))
		case !sameID(pai.VendorID, &cd.vendorID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("The PAI is for vendor %s, the CD's vendor_id is %s", idHex(pai.VendorID), idHex(&cd.vendorID)))
		case dac.ProductID != nil && !slices.Contains(cd.productIDs, *dac.ProductID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("The DAC is for product %s, the CD's product_id_array is %s", idHex(dac.ProductID), idList(cd.productIDs)))
		case pai.ProductID != nil && !slices.Contains(cd.productIDs, *pai.ProductID):
			return fail(CertificationDeclarationFieldMismatch, fmt.Sprintf("The PAI is for product %s, the CD's product_id_array is %s", idHex(pai.ProductID), idList(cd.productIDs)))
		}
	}

	// authorized_paa_list, which needs the PAA (DAV:665-683).
	if cd.authorizedPAAList != nil {
		if paa != nil {
			ski := paa.X509.SubjectKeyId
			if !slices.ContainsFunc(cd.authorizedPAAList, func(e []byte) bool { return bytes.Equal(e, ski) }) {
				return fail(CertificationDeclarationFieldMismatch, "The CD's authorized_paa_list does not have this PAA")
			}
		} else {
			*findings = append(*findings, Finding{Level: LevelWarning, Check: DclServiceUnavailable, Message: "The CD's authorized_paa_list was not checked, for want of a trust store"})
		}
	}
	return nil
}

// parsePeerCertificate is DeviceAttestationValidator.ts:175-209 at
// 2fc8945be: an empty certificate, or one that does not parse, is
// CertificateUnparseable; one that parses but breaks its profile is
// DacFormatInvalid or PaiFormatInvalid.
func parsePeerCertificate(kind attestcert.Kind, der []byte) (*attestcert.Cert, error) {
	if len(der) == 0 {
		return nil, fail(CertificateUnparseable, "Device returned an empty "+kind.String()+" certificate")
	}
	c, err := attestcert.Parse(der, kind, false)
	switch {
	case err == nil:
		return c, nil
	case attestcert.IsProfileError(err):
		check := PaiFormatInvalid
		if kind == attestcert.KindDAC {
			check = DacFormatInvalid
		}
		return nil, &Error{Check: check, Message: fmt.Sprintf("The %s does not have the %s certificate profile: %v", kind, kind, err), Err: err}
	default:
		return nil, &Error{Check: CertificateUnparseable, Message: "The " + kind.String() + " does not parse: " + err.Error(), Err: err}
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
// 2fc8945be: a BasicInformation value the device did not report is named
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
// DER INTEGER content (Certificate.ts:687 at 2fc8945be), mattercert.SerialNumberContent.
func serialBytes(n *big.Int) []byte { return mattercert.SerialNumberContent(n) }
