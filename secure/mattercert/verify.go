// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package mattercert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// Verifier validates a NOC chain against a fabric root.
//
// Two roles:
//
//   - Sigma: the responder side of CASE looks up the local root
//     for the fabric the initiator claims, then asks the verifier
//     to validate the initiator's NOC + optional ICAC chain.
//
//   - Commissioning (Stufe 6): after AddNOC the bridge inspects
//     its own newly-issued NOC + ICAC against the trusted root
//     supplied by AddTrustedRootCertificate.
//
// The verifier carries a clock so tests can pin "now" via a
// [TimeSource] implementation; production code uses [clock.System].
type Verifier struct {
	root *ecdsa.PublicKey
	// rootSKID is the root certificate's subjectKeyIdentifier when the
	// verifier was built from the certificate ([NewVerifierFromRCAC]);
	// unset (hasRootSKID false) when only the root's public key is known
	// ([NewVerifier]).
	// It is an array, not a slice, so the Verifier stays comparable.
	rootSKID    [20]byte
	hasRootSKID bool
	// rootFabricID is the root certificate's matter-fabric-id when the
	// certificate is known and carries one (optional on a root, §6.5.6.1):
	// a NOC's fabric id must then equal it, as it must equal the ICAC's
	// (matter.js Noc.ts:119-135 at db91886c).
	rootFabricID    datatype.FabricID
	hasRootFabricID bool
	now             TimeSource
}

// TimeSource returns the current time for NotBefore/NotAfter checks: the
// one method of the module's time port, [clock.Clock], that a verifier
// needs, so a [clock.Clock] is passed to [NewVerifier] as it is.
type TimeSource interface {
	Now() time.Time
}

// FixedTime returns a [TimeSource] that always reports t — for tests.
type FixedTime struct{ T time.Time }

// Now implements [TimeSource].
func (f FixedTime) Now() time.Time { return f.T }

// Verification errors.
var (
	// ErrSignatureInvalid is returned when an ECDSA verify fails.
	ErrSignatureInvalid = errors.New("mattercert: signature invalid")
	// ErrChainBroken is returned when the chain does not link up
	// (e.g. NOC issuer != ICAC subject, or ICAC issuer != Root subject).
	ErrChainBroken = errors.New("mattercert: certificate chain broken")
	// ErrInvalidRCAC is returned when a Root CA certificate fails the
	// structural checks that go beyond signature verification.
	ErrInvalidRCAC = errors.New("mattercert: RCAC structural validation failed")
)

// KeyUsage bit masks per Matter §6.5.1.4 (mirrors RFC 5280 §4.2.1.3).
const (
	// KeyUsageKeyCertSign must be set on every CA certificate.
	// Mirrors chip src/credentials/CHIPCert.cpp ValidateChipRCAC keyCertSign check.
	KeyUsageKeyCertSign uint16 = 1 << 5
	// KeyUsageCRLSign is defined for completeness; chip does NOT require it
	// on an RCAC — only keyCertSign is mandatory per CHIPCert.cpp:1141.
	// Kept as a named constant so callers can inspect the bit without
	// hard-coding the mask, but ValidateRCAC intentionally omits it.
	KeyUsageCRLSign uint16 = 1 << 6
)

// ValidateRCAC checks the structural invariants that matter.js and chip
// enforce on Root CA certificates (each rule below names its source) beyond what the chain verifier already covers:
//
//   - The subject is a root's: an rcac-id, no node-id, no icac-id, no
//     fabric id of 0, no CATs.
//   - Subject == Issuer (self-signed: the RCAC-ID in both must match).
//   - SubjectKeyIdentifier and AuthorityKeyIdentifier present, 20 bytes
//     each, and equal (self-signed key binding).
//   - BasicConstraints present with is-ca set.
//   - KeyUsage extension present with keyCertSign set (cRLSign is NOT required).
//   - No extendedKeyUsage extension.
//   - BasicConstraints PathLenConstraint, when PRESENT, must be ≤ 1 (Matter
//     restricts depth to one ICAC). chip CHIPCert.cpp:1136-1139 wraps the
//     bound in `if (mCertFlags.Has(kPathLenConstraintPresent))` — an RCAC
//     without an explicit PathLenConstraint passes (a missing constraint
//     means "no caller-imposed depth limit"), and PathLen=0 is also
//     accepted because chip imposes no lower bound.
//   - ECDSA self-signature verification: the RCAC must be signed by its own key.
//
// Follows connectedhomeip/src/credentials/CHIPCert.cpp:1116-1144
// ValidateChipRCAC. The certificate-type test is IsRoot (an rcac-id and no
// node-id) and refuses a root subject with an icac-id, a fabric id of 0 or
// CATs — the refusals chip (:1129, ChipDN::GetCertType :606-687) and
// matter.js (Rcac.ts:69-71, :74-76, :84-86) share. Differences: the
// self-signed test compares the subject's and issuer's RCAC-IDs, where
// chip compares the whole subject and issuer DN (:1131); a root subject
// with a firmware-signing-id is admitted, as matter.js admits it, where
// chip's certificate-type test refuses it; and the key usage needs
// keyCertSign only, as chip (:1141), where matter.js's Rcac.ts (:100-105)
// refuses a key usage other than 0x0060 or 0x0061. An extendedKeyUsage
// extension is refused, as matter.js's Rcac.ts (:107-110) refuses it, where
// chip's ValidateChipRCAC (:1116-1144) reads none (decision 539). The previous
// "PathLen must be present AND > 0" guards were stricter than chip and rejected the chip-tool / openssl
// commissioner default RCAC (Path­LenConstraint absent), breaking
// commissioning at SendTrustedRootCert with `BasicConstraints
// PathLenConstraint absent on RCAC`.
// Returns [ErrInvalidRCAC] (wrapping a descriptive message) when any check fails.
func ValidateRCAC(c *Certificate) error {
	if !c.IsRoot() {
		return fmt.Errorf("%w: cert is not a Root CA", ErrInvalidRCAC)
	}
	if err := checkDNLimits(c, "RCAC"); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRCAC, err)
	}
	// A root subject carries no icac-id, no fabric id of 0 and no CATs:
	// the refusals chip's certificate-type test (CHIPCert.cpp:1129,
	// ChipDN::GetCertType :606-687) and matter.js's Rcac.ts (:69-71,
	// :74-76, :84-86) share (R2-C2-par-0150, decision 516). A
	// firmware-signing-id stays admitted, as matter.js admits it.
	if c.Subject.HasICACID {
		return fmt.Errorf("%w: root subject carries a matter-icac-id", ErrInvalidRCAC)
	}
	if c.Subject.HasFabricID && c.Subject.MatterFabricID == 0 {
		return fmt.Errorf("%w: root subject carries a fabric id of 0", ErrInvalidRCAC)
	}
	if len(c.Subject.CASEAuthTags) > 0 {
		return fmt.Errorf("%w: root subject carries CASE Authenticated Tags", ErrInvalidRCAC)
	}
	// Self-signed: Subject RCAC-ID must equal Issuer RCAC-ID. chip
	// CHIPCert.cpp:1131 compares the whole DN, mSubjectDN.IsEqual(mIssuerDN);
	// this compares the RCAC-IDs only.
	if c.Subject.MatterRCACID != c.Issuer.MatterRCACID {
		return fmt.Errorf("%w: Subject RCAC-ID (0x%016X) != Issuer RCAC-ID (0x%016X); root must be self-signed",
			ErrInvalidRCAC, c.Subject.MatterRCACID, c.Issuer.MatterRCACID)
	}
	// SubjectKeyId and AuthorityKeyId present and 20 bytes each: matter.js
	// Rcac.ts:112-126 and chip (LoadCert CHIPCert.cpp:143-144, the
	// FixedByteSpan<kKeyIdentifierLength> read TLVReader.h:481,
	// CHIPCert.h:50) share the refusal; [DecodeDER] admits another length,
	// so it is checked here (R2-C2-par-0150, decision 523).
	if !c.Extensions.HasSubjectKeyID {
		return fmt.Errorf("%w: subjectKeyIdentifier absent", ErrInvalidRCAC)
	}
	if !c.Extensions.HasAuthorityKeyID {
		return fmt.Errorf("%w: authorityKeyIdentifier absent", ErrInvalidRCAC)
	}
	if n := len(c.Extensions.SubjectKeyID); n != keyIDSize {
		return fmt.Errorf("%w: subjectKeyIdentifier of %d bytes, want %d", ErrInvalidRCAC, n, keyIDSize)
	}
	if n := len(c.Extensions.AuthorityKeyID); n != keyIDSize {
		return fmt.Errorf("%w: authorityKeyIdentifier of %d bytes, want %d", ErrInvalidRCAC, n, keyIDSize)
	}
	// SubjectKeyId must equal AuthorityKeyId on a self-signed certificate.
	// Mirrors chip CHIPCert.cpp:1133 mSubjectKeyId.data_equal(mAuthKeyId).
	if !bytesEqual(c.Extensions.SubjectKeyID, c.Extensions.AuthorityKeyID) {
		return fmt.Errorf("%w: SubjectKeyId != AuthorityKeyId on self-signed RCAC", ErrInvalidRCAC)
	}
	// BasicConstraints must say is-ca: chip CHIPCert.cpp:1135
	// `VerifyOrReturnError(certData.mCertFlags.Has(CertFlags::kIsCA),
	// CHIP_ERROR_CERT_USAGE_NOT_ALLOWED);` (R2-C2-par-0150).
	if !c.Extensions.HasBasicConstraints || !c.Extensions.BasicConstraintsIsCA {
		return fmt.Errorf("%w: BasicConstraints says the root is not a CA", ErrInvalidRCAC)
	}
	// KeyUsage must include keyCertSign. chip checks ONLY kKeyCertSign;
	// cRLSign is NOT required by the Matter spec or chip.
	// Mirrors chip CHIPCert.cpp:1141 KeyUsageFlags::kKeyCertSign.
	if !c.Extensions.HasKeyUsage {
		return fmt.Errorf("%w: KeyUsage extension absent", ErrInvalidRCAC)
	}
	if c.Extensions.KeyUsage&KeyUsageKeyCertSign == 0 {
		return fmt.Errorf("%w: KeyUsage=0x%04X missing keyCertSign (bit 5)",
			ErrInvalidRCAC, c.Extensions.KeyUsage)
	}
	// No extendedKeyUsage on a root: matter.js
	// packages/protocol/src/certificate/kinds/Rcac.ts:107-110 at db91886c
	// ("The extended key usage extension SHALL NOT be present.") refuses
	// it; chip's ValidateChipRCAC (CHIPCert.cpp:1116-1144) reads none, and
	// matter.js decides (decision 539).
	if c.Extensions.HasExtendedKeyUsage {
		return fmt.Errorf("%w: extendedKeyUsage present on a root", ErrInvalidRCAC)
	}
	// BasicConstraints PathLenConstraint, when present, must be ≤ 1
	// (Matter restricts depth to at most one ICAC per §6.5.2.3).
	// chip CHIPCert.cpp:1136-1139 ONLY checks the upper bound and ONLY
	// when the constraint is present — an RCAC without an explicit
	// PathLenConstraint (chip-tool / openssl default) is accepted.
	if c.Extensions.BasicConstraintsHasPathLen && c.Extensions.BasicConstraintsPathLen > 1 {
		return fmt.Errorf("%w: BasicConstraints PathLenConstraint=%d exceeds 1 (Matter allows at most one ICAC)",
			ErrInvalidRCAC, c.Extensions.BasicConstraintsPathLen)
	}
	// ECDSA self-signature: the RCAC must be signed by its own public key.
	// A commissioner that submits a foreign or unsigned root could later
	// break the CASE chain if the bridge accepts it silently.
	// Mirrors chip CHIPCert.cpp:1143 VerifyCertSignature(certData, certData).
	selfKey, err := c.PublicKeyECDSA()
	if err != nil {
		return fmt.Errorf("%w: cannot decode RCAC public key: %w", ErrInvalidRCAC, err)
	}
	if err := VerifySignature(c, selfKey); err != nil {
		return fmt.Errorf("%w: RCAC self-signature invalid: %w", ErrInvalidRCAC, err)
	}
	return nil
}

// bytesEqual returns true when a and b have identical length and contents.
func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// NewVerifier returns a verifier rooted at rootPubKey. The key must be
// a P-256 public key in uncompressed (0x04 prefix, 65 bytes) form —
// the canonical Matter root-CA public-key shape.
//
// Without the root certificate the verifier does not know the root's
// subjectKeyIdentifier, so the authorityKeyIdentifier of a NOC the root
// signs directly (no ICAC) is not checked against it, and an ICAC's
// authorityKeyIdentifier is not either; the signature still binds the
// chain to the root. [NewVerifierFromRCAC] checks both, as matter.js does.
func NewVerifier(rootPubKey []byte, ts TimeSource) (*Verifier, error) {
	if len(rootPubKey) != 65 || rootPubKey[0] != 0x04 {
		return nil, fmt.Errorf("%w: root pub key length=%d prefix=%#x", ErrMalformed, len(rootPubKey), rootPubKey[0])
	}
	root, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), rootPubKey)
	if err != nil {
		return nil, fmt.Errorf("%w: root pub key off-curve: %w", ErrMalformed, err)
	}
	if ts == nil {
		ts = clock.System{}
	}
	return &Verifier{
		root: root,
		now:  ts,
	}, nil
}

// NewVerifierFromRCAC returns a verifier rooted at the root certificate
// rcac (Matter TLV): its public key, as [NewVerifier], and its
// subjectKeyIdentifier, which the chain's authorityKeyIdentifiers must
// name — the NOC's when the root signs it directly, the ICAC's otherwise.
// Mirrors matter.js packages/protocol/src/certificate/kinds/Noc.ts:174-188
// and Icac.ts:154-159 at db91886c, which compare against
// `root.cert.extensions.subjectKeyIdentifier`.
func NewVerifierFromRCAC(rcac []byte, ts TimeSource) (*Verifier, error) {
	if len(rcac) > MaxOperationalCertTLVBytes {
		return nil, fmt.Errorf("%w: RCAC is %d bytes, over the %d-byte cap", ErrMalformed, len(rcac), MaxOperationalCertTLVBytes)
	}
	root, err := Decode(rcac)
	if err != nil {
		return nil, fmt.Errorf("rcac: %w", err)
	}
	return NewVerifierFromCertificate(root, ts)
}

// NewVerifierFromCertificate is [NewVerifierFromRCAC] on a decoded root
// certificate: its public key, its subject key identifier, and its
// matter-fabric-id when it carries one, which every NOC the verifier
// accepts must then match (matter.js Noc.ts:119-128 at db91886c,
// rootFabricId: "When any matter-fabric-id attributes are present in
// either the Matter Root CA Certificate or the Matter ICA Certificate,
// the value SHALL match the one present in the NOC").
func NewVerifierFromCertificate(root *Certificate, ts TimeSource) (*Verifier, error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root certificate", ErrMalformed)
	}
	if !root.IsRoot() {
		return nil, fmt.Errorf("%w: cert is not a root CA", ErrMalformed)
	}
	if !root.Extensions.HasSubjectKeyID || len(root.Extensions.SubjectKeyID) != 20 {
		return nil, fmt.Errorf("%w: RCAC subjectKeyIdentifier must be 160 bit", ErrMalformed)
	}
	v, err := NewVerifier(root.PublicKey, ts)
	if err != nil {
		return nil, err
	}
	v.rootSKID, v.hasRootSKID = [20]byte(root.Extensions.SubjectKeyID), true
	v.rootFabricID, v.hasRootFabricID = root.Subject.MatterFabricID, root.Subject.HasFabricID
	return v, nil
}

// PeerNodeIDFromNOC implements the [sigma.PeerNodeIDExtractor]
// optional surface. It decodes noc and returns the operational
// NodeID from the certificate subject. The Sigma responder pipes
// this into [channel.Config.PeerNodeID] so the AES-CCM nonce on
// the inbound secure channel (which uses the peer's own NodeID)
// matches.
func (v *Verifier) PeerNodeIDFromNOC(noc []byte) (datatype.NodeID, error) {
	c, err := Decode(noc)
	if err != nil {
		return 0, fmt.Errorf("noc decode: %w", err)
	}
	if !c.Subject.HasNodeID {
		return 0, fmt.Errorf("%w: NOC subject missing NodeID", ErrMalformed)
	}
	return c.Subject.MatterNodeID, nil
}

// PeerFabricIDFromNOC implements the [sigma.PeerFabricIDExtractor]
// optional surface. It decodes noc and returns the matter-fabric-id
// carried by the certificate subject (Matter §6.5.6.1).
//
// The chain walk in [Verifier.VerifyAndExtractPubKey] proves only that
// the peer NOC links back to this fabric's root — it never compares
// the subject's fabric-id. Two fabrics provisioned from one trust root
// would therefore accept each other's operational certificates, and a
// controller holding a fabric-B NOC could open a session tagged with
// fabric A and read fabric A's ACL-scoped data. The Sigma responder
// makes that comparison, but only for verifiers exposing this method,
// so dropping it here turns the check back into dead code. Mirrors
// matter.js packages/protocol/src/session/case/CaseServer.ts
// (`if (fabric.fabricId !== peerFabricId) throw new UnexpectedDataError`).
func (v *Verifier) PeerFabricIDFromNOC(noc []byte) (datatype.FabricID, error) {
	c, err := Decode(noc)
	if err != nil {
		return 0, fmt.Errorf("noc decode: %w", err)
	}
	if !c.Subject.HasFabricID {
		return 0, fmt.Errorf("%w: NOC subject missing FabricID", ErrMalformed)
	}
	return c.Subject.MatterFabricID, nil
}

// PeerCATsFromNOC implements the [sigma.PeerCATsExtractor] optional
// surface. It decodes noc and returns the list of CASE Authenticated
// Tags from the certificate subject. The Sigma responder pipes this
// into [channel.Config.PeerCATs] so the IM dispatcher's ACL gate can
// evaluate per-subject ACEs that target administrator groups (Matter
// §9.10.5.6 + chip src/access/AccessControl.cpp:481).
//
// Returns nil + no error when the NOC subject carries no CATs — that
// is the common case (single-admin fabrics). chip
// src/lib/core/CASEAuthTag.h enforces (identifier, version) packing
// inside a 32-bit CAT; the values stored here match that layout
// verbatim so [matchesCATSubject] decoding in the dispatcher round-trips.
func (v *Verifier) PeerCATsFromNOC(noc []byte) ([]uint32, error) {
	c, err := Decode(noc)
	if err != nil {
		return nil, fmt.Errorf("noc decode: %w", err)
	}
	if len(c.Subject.CASEAuthTags) == 0 {
		return nil, nil
	}
	out := make([]uint32, len(c.Subject.CASEAuthTags))
	copy(out, c.Subject.CASEAuthTags)
	return out, nil
}

// VerifyAndExtractPubKey is the [sigma.PeerVerifier] surface. It
// decodes the supplied NOC bytes, optionally walks an ICAC, and
// verifies the chain back to the verifier's root. Returns the
// operational public key embedded in the NOC.
//
// Errors translate into [sigma.ErrSignatureInvalid] at the Sigma
// layer; this method preserves the more specific error inside the
// returned wrapper for diagnostics.
func (v *Verifier) VerifyAndExtractPubKey(noc, icac []byte) (*ecdsa.PublicKey, error) {
	if len(noc) > MaxOperationalCertTLVBytes {
		return nil, fmt.Errorf("%w: NOC is %d bytes, over the %d-byte cap", ErrMalformed, len(noc), MaxOperationalCertTLVBytes)
	}
	if len(icac) > MaxOperationalCertTLVBytes {
		return nil, fmt.Errorf("%w: ICAC is %d bytes, over the %d-byte cap", ErrMalformed, len(icac), MaxOperationalCertTLVBytes)
	}
	nocCert, err := Decode(noc)
	if err != nil {
		return nil, fmt.Errorf("noc: %w", err)
	}
	if !nocCert.IsNOC() {
		return nil, fmt.Errorf("%w: cert is not a NOC", ErrMalformed)
	}
	if err := v.checkValidity(nocCert); err != nil {
		return nil, fmt.Errorf("noc: %w", err)
	}
	if err := checkNOCShape(nocCert); err != nil {
		return nil, fmt.Errorf("noc: %w", err)
	}
	// A root that names a fabric binds the NOC to it, with or without an
	// ICAC in between — matter.js Noc.ts:119-128 at db91886c (the ICAC's
	// fabric id is compared in checkICACShape).
	if v.hasRootFabricID && v.rootFabricID != nocCert.Subject.MatterFabricID {
		return nil, fmt.Errorf("%w: FabricId in NoC certificate does not match the fabricId in the parent certificate: root 0x%016X != NOC 0x%016X",
			ErrChainBroken, v.rootFabricID, nocCert.Subject.MatterFabricID)
	}

	var issuerKey *ecdsa.PublicKey
	if len(icac) > 0 {
		icacCert, err := Decode(icac)
		if err != nil {
			return nil, fmt.Errorf("icac: %w", err)
		}
		if !icacCert.IsICA() {
			return nil, fmt.Errorf("%w: cert is not an ICAC", ErrMalformed)
		}
		if err := v.checkValidity(icacCert); err != nil {
			return nil, fmt.Errorf("icac: %w", err)
		}
		if err := checkICACShape(icacCert, nocCert); err != nil {
			return nil, fmt.Errorf("icac: %w", err)
		}
		// The ICAC's authorityKeyIdentifier names the root when the root
		// certificate is known (matter.js Icac.ts:159-163).
		if v.hasRootSKID && !bytesEqual(icacCert.Extensions.AuthorityKeyID, v.rootSKID[:]) {
			return nil, fmt.Errorf("%w: ICAC authorityKeyIdentifier does not name the root", ErrChainBroken)
		}
		// ICAC must be signed by the root.
		if err := VerifySignature(icacCert, v.root); err != nil {
			return nil, fmt.Errorf("icac: %w", err)
		}
		// NOC must be signed by ICAC.
		icacPub, err := icacCert.PublicKeyECDSA()
		if err != nil {
			return nil, fmt.Errorf("icac: %w", err)
		}
		// The NOC's issuer is the certificate whose subjectKeyIdentifier
		// its authorityKeyIdentifier names: the ICAC, or the root when a
		// root-signed NOC is presented together with an ICAC; an AKID that
		// names neither is refused. Mirrors matter.js
		// packages/protocol/src/certificate/kinds/Noc.ts:174-188 at
		// db91886c. The verifier holds the root's public key, not its
		// certificate unless it was built by [NewVerifierFromRCAC]: without
		// it, the root's subjectKeyIdentifier is the one the root-signed
		// ICAC names as its authorityKeyIdentifier, which matter.js
		// requires to be equal (Icac.ts:154-159) and the check above
		// enforces when the root certificate is known.
		rootSKID := icacCert.Extensions.AuthorityKeyID
		if v.hasRootSKID {
			rootSKID = v.rootSKID[:]
		}
		switch {
		case bytesEqual(nocCert.Extensions.AuthorityKeyID, icacCert.Extensions.SubjectKeyID):
			issuerKey = icacPub
			// Chain link check: NOC.Issuer.MatterICACID == ICAC.Subject.MatterICACID.
			if nocCert.Issuer.MatterICACID != icacCert.Subject.MatterICACID || !icacCert.Subject.HasICACID {
				return nil, fmt.Errorf("%w: NOC issuer ICAC-ID does not match ICAC subject", ErrChainBroken)
			}
		case bytesEqual(nocCert.Extensions.AuthorityKeyID, rootSKID):
			issuerKey = v.root
		default:
			return nil, fmt.Errorf("%w: NOC authorityKeyIdentifier names neither the root nor the ICAC", ErrChainBroken)
		}
	} else {
		// NOC is signed directly by the root: its authorityKeyIdentifier
		// names the root's subjectKeyIdentifier, checked when the root
		// certificate is known. Mirrors matter.js Noc.ts:174-188 at
		// db91886c (no ICA: the issuer is the root or the NOC is refused).
		if v.hasRootSKID && !bytesEqual(nocCert.Extensions.AuthorityKeyID, v.rootSKID[:]) {
			return nil, fmt.Errorf("%w: NOC authorityKeyIdentifier does not name the root", ErrChainBroken)
		}
		issuerKey = v.root
	}

	if err := VerifySignature(nocCert, issuerKey); err != nil {
		return nil, fmt.Errorf("noc: %w", err)
	}
	return nocCert.PublicKeyECDSA()
}

// MaxOperationalCertTLVBytes caps a Matter operational certificate (NOC,
// ICAC, RCAC) in its TLV form — §6.1.3; mirrors matter.js
// OperationalBase.ts:19 MAX_TLV_BYTES.
const MaxOperationalCertTLVBytes = 400

// Operational node ids occupy 0x0000_0000_0000_0001 ..
// 0xFFFF_FFEF_FFFF_FFFF (§2.5.5); mirrors matter.js NodeId.isOperationalNodeId.
const maxOperationalNodeID = 0xFFFF_FFEF_FFFF_FFFF

// keyUsage bits as the Matter TLV cert carries them (RFC 5280 bit
// positions in a little-endian uint16 — matter.js ExtensionKeyUsageSchema).
const (
	keyUsageDigitalSignature   uint16 = 1 << 0
	keyUsageKeyCertSign        uint16 = 1 << 5
	keyUsageCRLSign            uint16 = 1 << 6
	extendedKeyUsageServerAuth uint8  = 1
	extendedKeyUsageClientAuth uint8  = 2
	maxCASEAuthTags                   = 3
)

// maxDNRDNs is the RDN count a Matter certificate's subject or issuer may
// carry — "All implementations SHALL reject Matter certificates with more
// than 5 RDNs in a single DN" (matter.js OperationalBase.ts:92-97 at
// db91886c; chip CHIP_CONFIG_CERT_MAX_RDN_ATTRIBUTES).
const maxDNRDNs = 5

// checkDNLimits applies the DN rules every operational certificate shares:
// at most [maxDNRDNs] RDNs in the subject and the issuer, and no
// matter-vvs-id — "The subject DN SHALL NOT encode any matter-vvs-id
// attribute" for a NOC (Noc.ts:109-111 at db91886c), an ICAC
// (Icac.ts:93-95) and an RCAC (Rcac.ts:89-90).
func checkDNLimits(c *Certificate, kind string) error {
	if n := len(c.Subject.Order); n > maxDNRDNs {
		return fmt.Errorf("%w: %s subject carries %d RDNs, at most %d allowed", ErrMalformed, kind, n, maxDNRDNs)
	}
	if n := len(c.Issuer.Order); n > maxDNRDNs {
		return fmt.Errorf("%w: %s issuer carries %d RDNs, at most %d allowed", ErrMalformed, kind, n, maxDNRDNs)
	}
	if c.Subject.HasVVSID {
		return fmt.Errorf("%w: %s subject must not carry a matter-vvs-id", ErrMalformed, kind)
	}
	return nil
}

// CheckCASEAuthTags reports whether the subject's CASE Authenticated Tags
// meet the NOC's rules: at most three, none of version 0, no identifier
// (the upper 16 bits) twice. A violation wraps [ErrMalformed]. The chain
// verification of a NOC runs it too; a caller that judges a NOC before
// its chain — AddNOC and UpdateNOC, before the public key — runs it
// right after [Decode]. Mirrors matter.js
// packages/protocol/src/fabric/Fabric.ts:610-612 at db021da0
// (#verifyOperationalCert: CaseAuthenticatedTag.validateNocTagList,
// packages/types/src/datatype/CaseAuthenticatedTag.ts:96-105, after
// Noc.fromTlv, whose decode already refuses a fourth tag and a tag of
// version 0: packages/protocol/src/certificate/kinds/definitions/
// operational.ts:168, CaseAuthenticatedTag.ts:118-124).
func (c *Certificate) CheckCASEAuthTags() error {
	if len(c.Subject.CASEAuthTags) > maxCASEAuthTags {
		return fmt.Errorf("%w: NOC carries %d CATs, at most %d allowed", ErrMalformed, len(c.Subject.CASEAuthTags), maxCASEAuthTags)
	}
	seen := make(map[uint32]struct{}, len(c.Subject.CASEAuthTags))
	for _, cat := range c.Subject.CASEAuthTags {
		if cat&0xFFFF == 0 {
			return fmt.Errorf("%w: CAT 0x%08X has version 0", ErrMalformed, cat)
		}
		id := cat >> 16
		if _, dup := seen[id]; dup {
			return fmt.Errorf("%w: CAT identifier 0x%04X appears twice", ErrMalformed, id)
		}
		seen[id] = struct{}{}
	}
	return nil
}

// checkNOCShape applies the structural predicates a NOC must satisfy
// beyond carrying a node id and a fabric id. Mirrors matter.js
// packages/protocol/src/certificate/kinds/Noc.ts (validateFields + verify):
// not a CA, only the four operational identifiers in the subject, an
// operational node id, a non-zero fabric id, at most three CATs each with
// a non-zero version, keyUsage digitalSignature, extendedKeyUsage carrying
// serverAuth (Noc.ts:148-154 at db91886c: "CHIP requires only serverAuth
// and accepts other purposes", so clientAuth alone is refused — until the
// db021da0 lift either purpose passed here), and a 20-byte
// subjectKeyIdentifier. Every one of them is what keeps a
// cryptographically valid certificate from standing in for an identity it
// does not name.
func checkNOCShape(c *Certificate) error {
	if c.Subject.HasICACID || c.Subject.HasRCACID {
		return fmt.Errorf("%w: NOC subject must not carry an ICAC-ID or RCAC-ID", ErrMalformed)
	}
	if c.Subject.MatterNodeID == 0 || c.Subject.MatterNodeID > maxOperationalNodeID {
		return fmt.Errorf("%w: %w: 0x%016X", ErrMalformed, ErrNonOperationalNodeID, c.Subject.MatterNodeID)
	}
	if c.Subject.MatterFabricID == 0 {
		return fmt.Errorf("%w: NOC fabric id must not be 0", ErrMalformed)
	}
	if err := c.CheckCASEAuthTags(); err != nil {
		return err
	}
	// The DN limits after the CAT rules: a NOC with four CATs is "too many
	// CATs" (matter.js validateFields at decode, Noc.ts), not "too many
	// RDNs" (generalVerify, OperationalBase.ts:92-97 at db91886c).
	if err := checkDNLimits(c, "NOC"); err != nil {
		return err
	}
	ext := c.Extensions
	if ext.HasBasicConstraints && ext.BasicConstraintsIsCA {
		return fmt.Errorf("%w: NOC must not be a CA", ErrMalformed)
	}
	if !ext.HasKeyUsage || ext.KeyUsage&keyUsageDigitalSignature == 0 {
		return fmt.Errorf("%w: NOC keyUsage must carry digitalSignature", ErrMalformed)
	}
	if !ext.HasExtendedKeyUsage || !hasEKU(ext.ExtendedKeyUsage, extendedKeyUsageServerAuth) {
		return fmt.Errorf("%w: NOC extendedKeyUsage must carry serverAuth", ErrMalformed)
	}
	if !ext.HasSubjectKeyID || len(ext.SubjectKeyID) != 20 {
		return fmt.Errorf("%w: NOC subjectKeyIdentifier must be 160 bit", ErrMalformed)
	}
	// Mirrors matter.js Noc.ts:163-168: the authority key identifier
	// SHALL be present and 160 bit long.
	if !ext.HasAuthorityKeyID || len(ext.AuthorityKeyID) != 20 {
		return fmt.Errorf("%w: NOC authorityKeyIdentifier must be present and 160 bit", ErrMalformed)
	}
	return nil
}

// checkICACShape applies the ICAC predicates of matter.js Icac.ts
// (validateFields + verify): a CA with keyCertSign and cRLSign (optionally
// digitalSignature), no extendedKeyUsage, no node id, no CATs, a non-zero
// fabric id when it carries one, and — the predicate with teeth — a fabric
// id equal to the NOC's when both carry one. Without that last check an
// ICAC minted for fabric A could issue a NOC for fabric B under the same
// root, and the responder would open the session on B.
func checkICACShape(icac, noc *Certificate) error {
	if err := checkDNLimits(icac, "ICAC"); err != nil {
		return err
	}
	if icac.Subject.HasRCACID {
		return fmt.Errorf("%w: ICAC subject must not carry an RCAC-ID", ErrMalformed)
	}
	if len(icac.Subject.CASEAuthTags) > 0 {
		return fmt.Errorf("%w: ICAC must not carry CATs", ErrMalformed)
	}
	if icac.Subject.HasFabricID {
		if icac.Subject.MatterFabricID == 0 {
			return fmt.Errorf("%w: ICAC fabric id must not be 0", ErrMalformed)
		}
		if noc.Subject.HasFabricID && icac.Subject.MatterFabricID != noc.Subject.MatterFabricID {
			return fmt.Errorf("%w: ICAC fabric id 0x%016X does not match NOC fabric id 0x%016X",
				ErrChainBroken, icac.Subject.MatterFabricID, noc.Subject.MatterFabricID)
		}
	}
	ext := icac.Extensions
	if !ext.HasBasicConstraints || !ext.BasicConstraintsIsCA {
		return fmt.Errorf("%w: ICAC must be a CA", ErrMalformed)
	}
	if !ext.HasKeyUsage || ext.KeyUsage&^keyUsageDigitalSignature != keyUsageKeyCertSign|keyUsageCRLSign {
		return fmt.Errorf("%w: ICAC keyUsage must be keyCertSign and cRLSign (optionally digitalSignature), got %#04x", ErrMalformed, ext.KeyUsage)
	}
	if ext.HasExtendedKeyUsage && len(ext.ExtendedKeyUsage) > 0 {
		return fmt.Errorf("%w: ICAC must not carry an extendedKeyUsage", ErrMalformed)
	}
	if !ext.HasSubjectKeyID || len(ext.SubjectKeyID) != 20 {
		return fmt.Errorf("%w: ICAC subjectKeyIdentifier must be 160 bit", ErrMalformed)
	}
	// Mirrors matter.js Icac.ts:151-157: the authority key identifier
	// SHALL be present and 160 bit long.
	if !ext.HasAuthorityKeyID || len(ext.AuthorityKeyID) != 20 {
		return fmt.Errorf("%w: ICAC authorityKeyIdentifier must be present and 160 bit", ErrMalformed)
	}
	return nil
}

func hasEKU(list []uint8, wanted ...uint8) bool {
	for _, have := range list {
		if slices.Contains(wanted, have) {
			return true
		}
	}
	return false
}

// checkValidity confirms the certificate's NotBefore/NotAfter fields name
// representable times. It does NOT reject on the wall clock: matter.js
// OperationalBase.ts:95-102 only warns when notBefore lies in the future
// and never checks notAfter ("TODO: implement real checks when we add
// Last known Good UTC time"), and its own CA backdates every NOC by a
// year for the same reason — a bridge whose clock is behind the
// commissioner's (an RTC-less board before its first NTP sync, or a
// controller that mints the NOC with NotBefore = its own now) must not
// refuse AddNOC and every later CASE until the clock catches up. The
// spec's answer is Last-Known-Good-Time (§11.18.5); until that exists the
// gold standard's behaviour is the one to mirror. NotBefore / NotAfter
// are Matter-epoch seconds (offsets from 2000-01-01T00:00:00Z per
// §6.5.1.5).
func matterTimeRepresentable(matterSecs uint64) bool {
	const epoch = uint64(matterEpochUTCSeconds)
	return matterSecs <= ^uint64(0)-epoch
}

func (v *Verifier) checkValidity(c *Certificate) error {
	if !matterTimeRepresentable(c.NotBefore) {
		return fmt.Errorf("%w: NotBefore=%d does not name a representable time", ErrMalformed, c.NotBefore)
	}
	if c.NotAfter != 0 {
		if !matterTimeRepresentable(c.NotAfter) {
			return fmt.Errorf("%w: NotAfter=%d does not name a representable time", ErrMalformed, c.NotAfter)
		}
	}
	return nil
}

// VerifySignature ECDSA-verifies the certificate's Signature field
// against issuerKey. Per Matter Core §6.5 / matter.js
// Certificate.verifyChain the signature covers the certificate's
// **X.509 DER form** with the signatureAlgorithm + signature
// stripped — i.e. the TBSCertificate. Hashing the raw Matter TLV
// (our previous approach) only validates self-issued test certs and
// rejects every real-world commissioner's NOC, including Apple Home.
//
// The TBS is [TBSToDER]'s, the TLV serial copied verbatim as
// connectedhomeip does. Only when c carries no kept TBS and its serial is
// not canonical ([SerialNumberIsCanonical]) is a second TBS tried, once:
// the serial re-encoded as matter.js's DerCodec does (DerCodec.ts:385-398),
// so a certificate matter.js's CA or go-fabric's before v0.34.0 signed
// keeps verifying. Both forms carry the same TLV serial octets — as the
// INTEGER content itself, or as the unsigned magnitude re-encoded — and
// either needs the issuer's signature over a TBS equal in every other
// field. A canonical serial gets exactly one check. BD-Matter-CertSerialIsDERIntegerContent.
func VerifySignature(c *Certificate, issuerKey *ecdsa.PublicKey) error {
	if len(c.Signature) != 64 {
		return fmt.Errorf("%w: signature length=%d", ErrMalformed, len(c.Signature))
	}
	r := new(big.Int).SetBytes(c.Signature[:32])
	s := new(big.Int).SetBytes(c.Signature[32:])

	tbs, err := TBSToDER(c)
	if err != nil {
		return fmt.Errorf("rebuild tbs der: %w", err)
	}
	hash := sha256.Sum256(tbs)
	if ecdsa.Verify(issuerKey, hash[:], r, s) {
		return nil
	}
	if len(c.TBSDER) > 0 || SerialNumberIsCanonical(c.SerialNumber) {
		return ErrSignatureInvalid
	}
	alt, err := tbsDERWithSerial(c, normalisedSerial(c.SerialNumber))
	if err != nil {
		return fmt.Errorf("rebuild tbs der: %w", err)
	}
	hash = sha256.Sum256(alt)
	if !ecdsa.Verify(issuerKey, hash[:], r, s) {
		return ErrSignatureInvalid
	}
	return nil
}
