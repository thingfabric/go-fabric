// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2022 Project CHIP Authors, Copyright 2019 Google LLC, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package mattercert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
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
// What it checks: the TLV shape and the certificate profile, the
// signatures up to the root, the identifier links (authorityKeyIdentifier
// against the root's subjectKeyIdentifier when the root certificate is
// known, the fabric ids along the chain) and the extensions. What it does
// not check is the validity period: a verifier carries no clock, because
// matter.js does not judge an operational certificate at the current time —
// a notBefore in the future is only logged, the throw commented out, and
// notAfter is not compared with anything
// (packages/protocol/src/certificate/kinds/OperationalBase.ts:99-106 at
// effbe2151). Its notBefore and notAfter need only name a representable time.
//
// This file ports parts of matter.js
// packages/protocol/src/certificate/kinds/OperationalBase.ts, Noc.ts,
// Icac.ts and Rcac.ts: the checks each kind of certificate passes.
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
	// (matter.js Noc.ts:119-135 at effbe2151).
	rootFabricID    datatype.FabricID
	hasRootFabricID bool
	// rootRCACID is the root certificate's matter-rcac-id when the
	// certificate is known: the issuer of an ICAC must name it (matter.js
	// Icac.ts:110-117 at effbe2151).
	rootRCACID    uint64
	hasRootRCACID bool
}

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

// KeyUsage bit masks per Matter §6.5.11.2 (mirrors RFC 5280 §4.2.1.3).
const (
	// KeyUsageKeyCertSign must be set on every CA certificate.
	// Mirrors chip src/credentials/CHIPCert.cpp ValidateChipRCAC keyCertSign check.
	KeyUsageKeyCertSign uint16 = 1 << 5
	// KeyUsageCRLSign is defined for completeness; chip does NOT require it
	// on an RCAC — only keyCertSign is mandatory per CHIPCert.cpp:1143
	// at 043d5633.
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
//     restricts depth to one ICAC). chip CHIPCert.cpp:1138-1141 at
//     043d5633 wraps the bound in
//     `if (mCertFlags.Has(kPathLenConstraintPresent))` — an RCAC without an
//     explicit PathLenConstraint passes (a missing constraint means "no
//     caller-imposed depth limit"), and PathLen=0 is also accepted because
//     chip imposes no lower bound.
//   - ECDSA self-signature verification: the RCAC must be signed by its own key.
//
// Follows connectedhomeip/src/credentials/CHIPCert.cpp:1118-1146 at
// 043d5633, ValidateChipRCAC; matter.js lines are at effbe2151. The
// certificate-type test is IsRoot (an rcac-id and no node-id) and refuses
// a root subject with an icac-id, a fabric id of 0 or CATs — the refusals
// chip (:1131, ChipDN::GetCertType :607-689) and matter.js (Rcac.ts:69-71,
// :74-76, :84-86) share. Differences: the self-signed test compares the
// subject's and issuer's RCAC-IDs, where chip compares the whole subject and
// issuer DN (:1133); a root subject with a firmware-signing-id is admitted,
// as matter.js admits it, where chip's certificate-type test refuses it; and
// the key usage needs keyCertSign only, as chip (:1143), where matter.js's
// Rcac.ts (:100-105) refuses a key usage other than 0x0060 or 0x0061. An
// extendedKeyUsage extension is refused, as matter.js's Rcac.ts (:107-110)
// refuses it, where chip's ValidateChipRCAC (CHIPCert.cpp:1118-1146) reads
// none (decision 539). The previous "PathLen must be present AND > 0" guards
// were stricter than chip and rejected the chip-tool / openssl commissioner
// default RCAC (Path­LenConstraint absent), breaking commissioning at
// SendTrustedRootCert with `BasicConstraints PathLenConstraint absent on
// RCAC`. Returns [ErrInvalidRCAC] (wrapping a descriptive message) when any
// check fails.
func ValidateRCAC(c *Certificate) error {
	if !c.IsRoot() {
		return fmt.Errorf("%w: cert is not a Root CA", ErrInvalidRCAC)
	}
	if err := checkDNLimits(c, "RCAC"); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRCAC, err)
	}
	// A root subject carries no icac-id, no fabric id of 0 and no CATs:
	// the refusals chip's certificate-type test (CHIPCert.cpp:1131,
	// ChipDN::GetCertType :607-689, at 043d5633) and matter.js's Rcac.ts
	// (:69-71, :74-76, :84-86, at effbe2151) share (R2-C2-par-0150,
	// decision 516). A firmware-signing-id stays admitted, as matter.js admits it.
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
	// CHIPCert.cpp:1133 compares the whole DN, mSubjectDN.IsEqual(mIssuerDN);
	// this compares the RCAC-IDs only.
	if c.Subject.MatterRCACID != c.Issuer.MatterRCACID {
		return fmt.Errorf("%w: Subject RCAC-ID (0x%016X) != Issuer RCAC-ID (0x%016X); root must be self-signed",
			ErrInvalidRCAC, c.Subject.MatterRCACID, c.Issuer.MatterRCACID)
	}
	// SubjectKeyId and AuthorityKeyId present and 20 bytes each: matter.js
	// Rcac.ts:112-126 and chip (LoadCert CHIPCert.cpp:144-145, the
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
	// Mirrors chip CHIPCert.cpp:1135 mSubjectKeyId.data_equal(mAuthKeyId).
	if !bytesEqual(c.Extensions.SubjectKeyID, c.Extensions.AuthorityKeyID) {
		return fmt.Errorf("%w: SubjectKeyId != AuthorityKeyId on self-signed RCAC", ErrInvalidRCAC)
	}
	// BasicConstraints must say is-ca: chip CHIPCert.cpp:1137
	// `VerifyOrReturnError(certData.mCertFlags.Has(CertFlags::kIsCA),
	// CHIP_ERROR_CERT_USAGE_NOT_ALLOWED);` (R2-C2-par-0150).
	if !c.Extensions.HasBasicConstraints || !c.Extensions.BasicConstraintsIsCA {
		return fmt.Errorf("%w: BasicConstraints says the root is not a CA", ErrInvalidRCAC)
	}
	// KeyUsage must include keyCertSign. chip checks ONLY kKeyCertSign;
	// cRLSign is NOT required by the Matter spec or chip.
	// Mirrors chip CHIPCert.cpp:1143 KeyUsageFlags::kKeyCertSign.
	if !c.Extensions.HasKeyUsage {
		return fmt.Errorf("%w: KeyUsage extension absent", ErrInvalidRCAC)
	}
	if c.Extensions.KeyUsage&KeyUsageKeyCertSign == 0 {
		return fmt.Errorf("%w: KeyUsage=0x%04X missing keyCertSign (bit 5)",
			ErrInvalidRCAC, c.Extensions.KeyUsage)
	}
	// No extendedKeyUsage on a root: matter.js
	// packages/protocol/src/certificate/kinds/Rcac.ts:107-110 at effbe2151
	// refuses it (a SHALL NOT, Core §6.5.12); chip's ValidateChipRCAC (CHIPCert.cpp:1118-1146) reads none, and
	// matter.js decides (decision 539).
	if c.Extensions.HasExtendedKeyUsage {
		return fmt.Errorf("%w: extendedKeyUsage present on a root", ErrInvalidRCAC)
	}
	// BasicConstraints PathLenConstraint, when present, must be ≤ 1
	// (an operational chain has at most one ICAC below its root; the field is
	// Core §6.5.11.1's).
	// chip CHIPCert.cpp:1138-1141 ONLY checks the upper bound and ONLY
	// when the constraint is present — an RCAC without an explicit
	// PathLenConstraint (chip-tool / openssl default) is accepted.
	if c.Extensions.BasicConstraintsHasPathLen && c.Extensions.BasicConstraintsPathLen > 1 {
		return fmt.Errorf("%w: BasicConstraints PathLenConstraint=%d exceeds 1 (Matter allows at most one ICAC)",
			ErrInvalidRCAC, c.Extensions.BasicConstraintsPathLen)
	}
	// ECDSA self-signature: the RCAC must be signed by its own public key.
	// A commissioner that submits a foreign or unsigned root could later
	// break the CASE chain if the bridge accepts it silently.
	// Mirrors chip CHIPCert.cpp:1145 VerifyCertSignature(certData, certData).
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
func NewVerifier(rootPubKey []byte) (*Verifier, error) {
	if len(rootPubKey) != 65 {
		return nil, fmt.Errorf("%w: root pub key length=%d, want 65", ErrMalformed, len(rootPubKey))
	}
	if rootPubKey[0] != 0x04 {
		return nil, fmt.Errorf("%w: root pub key prefix=%#x, want 0x04", ErrMalformed, rootPubKey[0])
	}
	root, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), rootPubKey)
	if err != nil {
		return nil, fmt.Errorf("%w: root pub key off-curve: %w", ErrMalformed, err)
	}
	return &Verifier{root: root}, nil
}

// NewVerifierFromRCAC returns a verifier rooted at the root certificate
// rcac (Matter TLV): its public key, as [NewVerifier], and its
// subjectKeyIdentifier, which the chain's authorityKeyIdentifiers must
// name — the NOC's when the root signs it directly, the ICAC's otherwise.
// Mirrors matter.js packages/protocol/src/certificate/kinds/Noc.ts:174-188
// and Icac.ts:154-159 at effbe2151, which compare against
// `root.cert.extensions.subjectKeyIdentifier`.
func NewVerifierFromRCAC(rcac []byte) (*Verifier, error) {
	if len(rcac) > MaxOperationalCertTLVBytes {
		return nil, fmt.Errorf("%w: RCAC is %d bytes, over the %d-byte cap", ErrMalformed, len(rcac), MaxOperationalCertTLVBytes)
	}
	root, err := Decode(rcac)
	if err != nil {
		return nil, fmt.Errorf("rcac: %w", err)
	}
	return NewVerifierFromCertificate(root)
}

// NewVerifierFromCertificate is [NewVerifierFromRCAC] on a decoded root
// certificate: its public key, its subject key identifier, and its
// matter-fabric-id when it carries one, which every NOC the verifier
// accepts must then match (matter.js Noc.ts:119-128 at effbe2151,
// rootFabricId), and its matter-rcac-id, which the issuer of an ICAC must
// name (Icac.ts:110-117 at effbe2151).
func NewVerifierFromCertificate(root *Certificate) (*Verifier, error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root certificate", ErrMalformed)
	}
	if !root.IsRoot() {
		return nil, fmt.Errorf("%w: cert is not a root CA", ErrMalformed)
	}
	if !root.Extensions.HasSubjectKeyID || len(root.Extensions.SubjectKeyID) != 20 {
		return nil, fmt.Errorf("%w: RCAC subjectKeyIdentifier must be 160 bit", ErrMalformed)
	}
	v, err := NewVerifier(root.PublicKey)
	if err != nil {
		return nil, err
	}
	v.rootSKID, v.hasRootSKID = [20]byte(root.Extensions.SubjectKeyID), true
	v.rootFabricID, v.hasRootFabricID = root.Subject.MatterFabricID, root.Subject.HasFabricID
	v.rootRCACID, v.hasRootRCACID = root.Subject.MatterRCACID, true // IsRoot above: it carries one
	return v, nil
}

// Verify is the [sigma.PeerVerifier] surface. It decodes the supplied
// NOC bytes, optionally walks an ICAC, verifies the chain back to the
// verifier's root, and returns the peer identity read from the same
// decoded NOC: the operational public key, the subject's node id and
// fabric id, and its CASE Authenticated Tags (nil when it carries none).
// The subject is part of the NOC shape check, so a NOC whose node id,
// fabric id or CATs are missing or malformed fails here rather than
// yielding part of an identity.
//
// The chain walk proves only that the NOC links back to this fabric's
// root — it never compares the subject's fabric-id with the caller's
// fabric. Two fabrics provisioned from one trust root would accept each
// other's operational certificates, so the handshake compares
// PeerIdentity.FabricID itself.
//
// The CATs keep chip's (identifier, version) packing inside a 32-bit
// value (src/lib/core/CASEAuthTag.h), so the dispatcher's CAT-subject
// match round-trips them.
//
// Errors translate into [sigma.ErrSignatureInvalid] at the Sigma
// layer; this method preserves the more specific error inside the
// returned wrapper for diagnostics.
func (v *Verifier) Verify(noc, icac []byte) (sigma.PeerIdentity, error) {
	if len(noc) > MaxOperationalCertTLVBytes {
		return sigma.PeerIdentity{}, fmt.Errorf("%w: NOC is %d bytes, over the %d-byte cap", ErrMalformed, len(noc), MaxOperationalCertTLVBytes)
	}
	if len(icac) > MaxOperationalCertTLVBytes {
		return sigma.PeerIdentity{}, fmt.Errorf("%w: ICAC is %d bytes, over the %d-byte cap", ErrMalformed, len(icac), MaxOperationalCertTLVBytes)
	}
	nocCert, err := Decode(noc)
	if err != nil {
		return sigma.PeerIdentity{}, fmt.Errorf("noc: %w", err)
	}
	if !nocCert.IsNOC() {
		return sigma.PeerIdentity{}, fmt.Errorf("%w: cert is not a NOC", ErrMalformed)
	}
	if err := v.checkValidity(nocCert); err != nil {
		return sigma.PeerIdentity{}, fmt.Errorf("noc: %w", err)
	}
	if err := checkNOCShape(nocCert); err != nil {
		return sigma.PeerIdentity{}, fmt.Errorf("noc: %w", err)
	}
	// A root that names a fabric binds the NOC to it, with or without an
	// ICAC in between — matter.js Noc.ts:119-128 at effbe2151 (the ICAC's
	// fabric id is compared in checkICACShape).
	if v.hasRootFabricID && v.rootFabricID != nocCert.Subject.MatterFabricID {
		return sigma.PeerIdentity{}, fmt.Errorf("%w: FabricId in NoC certificate does not match the fabricId in the parent certificate: root 0x%016X != NOC 0x%016X",
			ErrChainBroken, v.rootFabricID, nocCert.Subject.MatterFabricID)
	}

	var issuerKey *ecdsa.PublicKey
	if len(icac) > 0 {
		icacCert, err := Decode(icac)
		if err != nil {
			return sigma.PeerIdentity{}, fmt.Errorf("icac: %w", err)
		}
		if !icacCert.IsICA() {
			return sigma.PeerIdentity{}, fmt.Errorf("%w: cert is not an ICAC", ErrMalformed)
		}
		if err := v.checkValidity(icacCert); err != nil {
			return sigma.PeerIdentity{}, fmt.Errorf("icac: %w", err)
		}
		if err := checkICACShape(icacCert, nocCert); err != nil {
			return sigma.PeerIdentity{}, fmt.Errorf("icac: %w", err)
		}
		if err := v.checkICACNamesRoot(icacCert); err != nil {
			return sigma.PeerIdentity{}, err
		}
		// ICAC must be signed by the root.
		if err := VerifySignature(icacCert, v.root); err != nil {
			return sigma.PeerIdentity{}, fmt.Errorf("icac: %w", err)
		}
		// NOC must be signed by ICAC.
		icacPub, err := icacCert.PublicKeyECDSA()
		if err != nil {
			return sigma.PeerIdentity{}, fmt.Errorf("icac: %w", err)
		}
		// The NOC's issuer is the certificate whose subjectKeyIdentifier
		// its authorityKeyIdentifier names: the ICAC, or the root when a
		// root-signed NOC is presented together with an ICAC; an AKID that
		// names neither is refused. Mirrors matter.js
		// packages/protocol/src/certificate/kinds/Noc.ts:174-188 at
		// effbe2151. The verifier holds the root's public key, not its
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
				return sigma.PeerIdentity{}, fmt.Errorf("%w: NOC issuer ICAC-ID does not match ICAC subject", ErrChainBroken)
			}
		case bytesEqual(nocCert.Extensions.AuthorityKeyID, rootSKID):
			issuerKey = v.root
		default:
			return sigma.PeerIdentity{}, fmt.Errorf("%w: NOC authorityKeyIdentifier names neither the root nor the ICAC", ErrChainBroken)
		}
	} else {
		// NOC is signed directly by the root: its authorityKeyIdentifier
		// names the root's subjectKeyIdentifier, checked when the root
		// certificate is known. Mirrors matter.js Noc.ts:174-188 at
		// effbe2151 (no ICA: the issuer is the root or the NOC is refused).
		if v.hasRootSKID && !bytesEqual(nocCert.Extensions.AuthorityKeyID, v.rootSKID[:]) {
			return sigma.PeerIdentity{}, fmt.Errorf("%w: NOC authorityKeyIdentifier does not name the root", ErrChainBroken)
		}
		issuerKey = v.root
	}

	if err := VerifySignature(nocCert, issuerKey); err != nil {
		return sigma.PeerIdentity{}, fmt.Errorf("noc: %w", err)
	}
	pub, err := nocCert.PublicKeyECDSA()
	if err != nil {
		return sigma.PeerIdentity{}, err
	}
	id := sigma.PeerIdentity{
		PublicKey: pub,
		NodeID:    nocCert.Subject.MatterNodeID,
		FabricID:  nocCert.Subject.MatterFabricID,
	}
	if len(nocCert.Subject.CASEAuthTags) > 0 {
		id.CATs = append([]uint32(nil), nocCert.Subject.CASEAuthTags...)
	}
	return id, nil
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
// carry; one with more is refused (matter.js OperationalBase.ts:92-97 at
// effbe2151; chip CHIP_CONFIG_CERT_MAX_RDN_ATTRIBUTES).
const maxDNRDNs = 5

// checkDNLimits applies the DN rules every operational certificate shares:
// at most [maxDNRDNs] RDNs in the subject and the issuer, and no
// matter-vvs-id in the subject: for a NOC (Noc.ts:109-111 at effbe2151), an
// ICAC (Icac.ts:93-95) and an RCAC (Rcac.ts:89-90).
func checkDNLimits(c *Certificate, kind string) error {
	if n := rdnCount(&c.Subject); n > maxDNRDNs {
		return fmt.Errorf("%w: %s subject carries %d RDNs, at most %d allowed", ErrMalformed, kind, n, maxDNRDNs)
	}
	if n := rdnCount(&c.Issuer); n > maxDNRDNs {
		return fmt.Errorf("%w: %s issuer carries %d RDNs, at most %d allowed", ErrMalformed, kind, n, maxDNRDNs)
	}
	if c.Subject.HasVVSID {
		return fmt.Errorf("%w: %s subject must not carry a matter-vvs-id", ErrMalformed, kind)
	}
	return nil
}

// rdnCount is the number of attributes dn carries. Order is a sequence a caller
// may leave out of a name it builds, so it does not decide alone.
func rdnCount(dn *DistinguishedName) int {
	return max(len(dn.Order), len(canonicalDNOrder(dn)))
}

// CheckCASEAuthTags reports whether the subject's CASE Authenticated Tags
// meet the NOC's rules: at most three, none of version 0, no identifier
// (the upper 16 bits) twice. A violation wraps [ErrMalformed]. The chain
// verification of a NOC runs it too; a caller that judges a NOC before
// its chain — AddNOC and UpdateNOC, before the public key — runs it
// right after [Decode]. Mirrors matter.js
// packages/protocol/src/fabric/Fabric.ts:619-621 at effbe2151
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
// serverAuth (Noc.ts:148-154 at effbe2151: "CHIP requires only serverAuth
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
	// RDNs" (generalVerify, OperationalBase.ts:91-97 at effbe2151).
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

// checkICACNamesRoot checks the links from an ICAC to the root when the root
// certificate is known: the issuer's matter-rcac-id (matter.js
// Icac.ts:110-117 at effbe2151) and the authorityKeyIdentifier
// (Icac.ts:159-163). matter.js compares the ids of an ICAC only, not those
// of a NOC the root issued itself.
func (v *Verifier) checkICACNamesRoot(icac *Certificate) error {
	if v.hasRootRCACID && (!icac.Issuer.HasRCACID || icac.Issuer.MatterRCACID != v.rootRCACID) {
		return fmt.Errorf("%w: ICAC issuer RCAC-ID 0x%016X is not the root's 0x%016X",
			ErrChainBroken, icac.Issuer.MatterRCACID, v.rootRCACID)
	}
	if v.hasRootSKID && !bytesEqual(icac.Extensions.AuthorityKeyID, v.rootSKID[:]) {
		return fmt.Errorf("%w: ICAC authorityKeyIdentifier does not name the root", ErrChainBroken)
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
// OperationalBase.ts:99-106 at effbe2151 only warns when notBefore lies in the future
// and never checks notAfter (a TODO there), and its own CA backdates every certificate
// it issues by a year (CertificateAuthority.ts:233, :263, :304) — a
// bridge whose clock is behind the
// commissioner's (an RTC-less board before its first NTP sync, or a
// controller that mints the NOC with NotBefore = its own now) must not
// refuse AddNOC and every later CASE until the clock catches up. The
// spec's answer is Last-Known-Good-Time (§3.5.6.1); until that exists the
// gold standard's behaviour is the one to mirror. NotBefore / NotAfter
// are Matter-epoch seconds (offsets from 2000-01-01T00:00:00Z per
// §6.5.7).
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
