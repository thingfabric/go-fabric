// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package jcm

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/attestation"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// Errors of the Vendor ID Verification procedure.
var (
	// ErrNoSession is a signer without the session to sign on — chip's
	// CHIP_ERROR_INCORRECT_STATE (VendorIdVerificationClient.cpp:152-156,
	// :169-174).
	ErrNoSession = errors.New("jcm: no session to the peer")
	// ErrNoTrustAnchor is a lookup that found no operational trust anchor
	// (CHIP_ERROR_CERT_NOT_FOUND of the delegate).
	ErrNoTrustAnchor = errors.New("jcm: no operational trust anchor")
	// ErrSignature is a signature that does not verify — chip's
	// CHIP_ERROR_INVALID_SIGNATURE (VendorIdVerificationClient.cpp:95-96).
	ErrSignature = errors.New("jcm: VID verification signature does not verify")
	// ErrStatement is a VID Verification Statement that does not hold: not
	// version 1 of its 85-byte form, no VVSC to check it with, a signer
	// key identifier other than the VVSC's, or a VVSC that fails its
	// profile (matter.js VendorIdVerification.ts:230-293 at 2fc8945be).
	ErrStatement = errors.New("jcm: VID Verification Statement does not verify")
)

// Statement layout, version 1 — VIDVerificationStatement := statement_version
// || vid_verification_signer_skid || vid_verification_statement_signature
// (chip CHIPCryptoPAL.h:127-141 at 043d5633, kVendorIdVerificationStatementV1Size
// == 85; matter.js VERIFICATION_STATEMENT_VERSION 0x21,
// VendorIdVerification.ts:36, VERIFICATION_STATEMENT_SIZE :44).
const (
	statementVersion1 = 0x21
	statementSize     = 1 + 20 + 64
)

// Signer sends SignVIDVerificationRequest to the peer and returns its
// response with the AttestationChallenge of the session it was sent on —
// chip's InvokeCommandRequest and the session getter of VerifyVendorId
// (VendorIdVerificationClient.cpp:127-187).
type Signer interface {
	SignVIDVerification(ctx context.Context, fabricIndex datatype.FabricIndex, clientChallenge []byte) (resp opcreds.SignVidVerificationResponse, attestationChallenge []byte, err error)
}

// DecodeSignVIDVerificationResponse decodes the peer's answer to
// SignVIDVerificationRequest for a [Signer]. The response of a peer is not held
// to its fields' constraints by the decoder ([spec.Received]), so what they say
// of a response a verification may rest on is checked here: a fabric index a
// fabric has, a binding version from 1, a signature that is not empty. [Verify]
// judges the signature itself.
func DecodeSignVIDVerificationResponse(n spec.Node) (opcreds.SignVidVerificationResponse, error) {
	r, err := spec.DecodeStruct[opcreds.SignVidVerificationResponse](n)
	switch {
	case err != nil:
	case !r.FabricIndex.IsValid():
		err = fmt.Errorf("jcm: SignVIDVerificationResponse names fabric index %d, which no fabric has", r.FabricIndex)
	case r.FabricBindingVersion == 0:
		err = errors.New("jcm: SignVIDVerificationResponse with fabric binding version 0")
	case len(r.Signature) == 0:
		err = errors.New("jcm: SignVIDVerificationResponse without a signature")
	}
	if err != nil {
		return opcreds.SignVidVerificationResponse{}, err
	}
	return r, nil
}

// TrustAnchorLookup finds the globally trusted root of vendorID whose
// SubjectKeyID is subjectKeyID (the Operational Trust Anchors schema of
// the DCL) — chip's OnLookupOperationalTrustAnchor
// (VendorIdVerificationClient.h:66-67).
type TrustAnchorLookup func(ctx context.Context, vendorID datatype.VendorID, subjectKeyID []byte) (globallyTrustedRoot []byte, err error)

// SelfAnchored is a [TrustAnchorLookup] that answers with the
// administrator's own RCAC — the root the device under commissioning
// named itself — so step 12b checks the NOC chain against that root a
// second time and the device vouches for its own vendor id. It verifies
// nothing about the vendor: an explicit opt-in for tests and the example
// controller, never a default. It works inside [VerifyVendorID] and
// [Verify], which carry the administrator's RCAC to it in their context;
// anywhere else it finds no anchor ([ErrNoTrustAnchor]).
func SelfAnchored(ctx context.Context, _ datatype.VendorID, _ []byte) ([]byte, error) {
	if rcac, ok := ctx.Value(adminRCACKey{}).([]byte); ok && len(rcac) > 0 {
		return rcac, nil
	}
	return nil, ErrNoTrustAnchor
}

// adminRCACKey carries the administrator's RCAC to [SelfAnchored].
type adminRCACKey struct{}

// ModuleRequestKey marks adminRCACKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (adminRCACKey) ModuleRequestKey() {}

// VerifyVendorID runs the Vendor ID Verification procedure on info's
// administrator fabric: a random 32-byte client challenge, the peer's
// SignVIDVerificationResponse, then [Verify]. random nil is crypto/rand.
// Mirrors VendorIdVerificationClient.cpp:127-187 (VerifyVendorId) and the
// response callback :145-162.
func VerifyVendorID(ctx context.Context, signer Signer, info *Info, lookup TrustAnchorLookup, random io.Reader) error {
	if signer == nil {
		return ErrNoSession // VendorIdVerificationClient.cpp:169-174
	}
	if random == nil {
		random = rand.Reader
	}
	challenge := make([]byte, attestation.VendorChallengeSize) // VendorIdVerificationClient.cpp:135-137
	if _, err := io.ReadFull(random, challenge); err != nil {
		return fmt.Errorf("jcm: client challenge: %w", err)
	}
	resp, sessionChallenge, err := signer.SignVIDVerification(ctx, info.AdminFabricIndex, challenge) // VendorIdVerificationClient.cpp:142-143, :178-179
	if err != nil {
		return err // VendorIdVerificationClient.cpp:164-167
	}
	return Verify(ctx, info, challenge, sessionChallenge, resp, lookup) // VendorIdVerificationClient.cpp:158-161
}

// Verify checks a SignVIDVerificationResponse against info: the fabric
// binding message over the RCAC's public key, fabric id and vendor id; the
// signature by the NOC's key over the to-be-signed message; the NOC chain
// against the fabric's RCAC; the fabric id of the NOC's subject against
// info's, which chip does not compare; and — without a VID Verification Statement —
// the chain against the globally trusted root lookup finds for the vendor
// id and the RCAC's SubjectKeyID (step 12b). Mirrors
// VendorIdVerificationClient.cpp:51-125 (Verify), :28-49
// (VerifyNOCCertificateChain), CHIPCryptoPAL.cpp:943-968
// (GenerateVendorFabricBindingMessage) and :970-1000
// (GenerateVendorIdVerificationToBeSigned). With a statement in info
// (step 12a, which chip does not support, :103-104) the to-be-signed
// message carries it, and [verifyStatement] checks it.
func Verify(ctx context.Context, info *Info, clientChallenge, attestationChallenge []byte, resp opcreds.SignVidVerificationResponse, lookup TrustAnchorLookup) error {
	// The administrator's RCAC travels to SelfAnchored in the context.
	ctx = context.WithValue(ctx, adminRCACKey{}, info.AdminRCAC)
	rcac, err := mattercert.Decode(info.AdminRCAC) // VendorIdVerificationClient.cpp:63-66
	if err != nil {
		return fmt.Errorf("jcm: RCAC: %w", err)
	}
	statement := info.AdminVIDVerificationStatement
	binding := attestation.VendorBinding{RootPublicKey: rcac.PublicKey, FabricID: info.AdminFabricID, VendorID: info.AdminVendorID}
	tbs, err := binding.ToBeSigned(clientChallenge, attestationChallenge, info.AdminFabricIndex, statement) // VendorIdVerificationClient.cpp:68-82
	if err != nil {
		return fmt.Errorf("jcm: %w", err)
	}
	noc, err := mattercert.Decode(info.AdminNOC) // VendorIdVerificationClient.cpp:84-87
	if err != nil {
		return fmt.Errorf("jcm: NOC: %w", err)
	}
	nocKey, err := noc.PublicKeyECDSA()
	if err != nil {
		return fmt.Errorf("jcm: NOC: %w", err)
	}
	if !verifyRaw(nocKey, tbs, resp.Signature) { // VendorIdVerificationClient.cpp:89-96
		return ErrSignature
	}
	admin, err := verifyChain(info.AdminNOC, info.AdminICAC, rcac.PublicKey) // VendorIdVerificationClient.cpp:98-101, Verify
	if err != nil {
		return err
	}
	// The signature covers the fabric id info states, and the signer is who
	// states it; the certificate says which fabric the administrator is of. As
	// with matter.js, which builds the message it verifies from the NOC
	// subject's fabric id (verifyData, VendorIdVerification.ts:177-220 at
	// 2fc8945be), a difference is a signature that does not verify.
	if admin.FabricID != info.AdminFabricID {
		return fmt.Errorf("%w: the NOC is of fabric %016X, the peer stated %016X", ErrSignature, uint64(admin.FabricID), uint64(info.AdminFabricID))
	}
	if len(statement) > 0 {
		return verifyStatement(ctx, info, binding, lookup)
	}
	if lookup == nil {
		return ErrNoTrustAnchor
	}
	root, err := lookup(ctx, info.AdminVendorID, rcac.Extensions.SubjectKeyID()) // VendorIdVerificationClient.cpp:110-114
	if err != nil {
		return err
	}
	trusted, err := mattercert.Decode(root)
	if err != nil {
		return fmt.Errorf("jcm: globally trusted root: %w", err)
	}
	_, err = verifyChain(info.AdminNOC, info.AdminICAC, trusted.PublicKey) // VendorIdVerificationClient.cpp:116-120, Verify
	return err
}

// verifyStatement is step 12a, the VID Verification Statement path: the
// statement is version 1 of its 85-byte form; the administrator's VVSC
// holds the VVSC profile (mattercert.DecodeVVSC, Vvsc.ts at 2fc8945be); its
// SubjectKeyID is the statement's signer key identifier; its key signed
// statement_version || vendor_fabric_binding_message || signer_skid; and
// a trust anchor of the vendor — lookup for the vendor id and the VVSC's
// AuthorityKeyID — signed the VVSC. Mirrors matter.js
// VendorIdVerification.verifyData (VendorIdVerification.ts:177-293 at
// 2fc8945be, the statement part :230-293) with three differences, each failing closed where matter.js
// does not: a statement without a VVSC fails (matter.js returns true,
// "TODO Fail if not available!", :263-271); the VVSC's issuer is checked
// against a trust anchor (a TODO at :232-240); and the statement signature
// covers the 76-byte fabric binding message, as createStatementBytes
// names its input (:311-322), where matter.js passes the whole
// to-be-signed message (:282-286) — a message that carries the client
// and attestation challenges of one request, which a statement set once
// per fabric (SetVIDVerificationStatement, FabricDescriptorStruct field
// 6) cannot have been signed over. A VVSC under an intermediate
// certificate is refused: lookup's answer must have signed it.
func verifyStatement(ctx context.Context, info *Info, binding attestation.VendorBinding, lookup TrustAnchorLookup) error {
	s := info.AdminVIDVerificationStatement
	if len(s) != statementSize {
		return fmt.Errorf("%w: %d bytes, want %d", ErrStatement, len(s), statementSize)
	}
	if s[0] != statementVersion1 {
		return fmt.Errorf("%w: version %#x", ErrStatement, s[0])
	}
	skid, sig := s[1:21], s[21:]
	if len(info.AdminVVSC) == 0 {
		return fmt.Errorf("%w: no VVSC", ErrStatement)
	}
	vvsc, err := mattercert.DecodeVVSC(info.AdminVVSC)
	if err != nil {
		return fmt.Errorf("%w: VVSC: %w", ErrStatement, err)
	}
	if !bytes.Equal(vvsc.Extensions.SubjectKeyID(), skid) {
		return fmt.Errorf("%w: the signer key identifier is not the VVSC's", ErrStatement)
	}
	key, err := vvsc.PublicKeyECDSA()
	if err != nil {
		return fmt.Errorf("%w: VVSC: %w", ErrStatement, err)
	}
	bound, err := binding.Message()
	if err != nil {
		return fmt.Errorf("jcm: %w", err)
	}
	msg := slices.Concat([]byte{statementVersion1}, bound, skid)
	if !verifyRaw(key, msg, sig) {
		return ErrSignature
	}
	if lookup == nil {
		return ErrNoTrustAnchor
	}
	anchor, err := lookup(ctx, info.AdminVendorID, vvsc.Extensions.AuthorityKeyID())
	if err != nil {
		return err
	}
	root, err := mattercert.Decode(anchor)
	if err != nil {
		return fmt.Errorf("jcm: VVSC trust anchor: %w", err)
	}
	if err := mattercert.VerifyVVSCIssuedBy(vvsc, root.PublicKey); err != nil {
		return fmt.Errorf("%w: VVSC issuer: %w", ErrStatement, err)
	}
	return nil
}

// verifyRaw verifies a 64-byte r||s P-256 signature over SHA-256(msg)
// (P256PublicKey::ECDSA_validate_msg_signature).
func verifyRaw(pub *ecdsa.PublicKey, msg, sig []byte) bool {
	if len(sig) != 64 {
		return false
	}
	digest := sha256.Sum256(msg)
	return ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

// verifyChain validates the NOC (and ICAC, if any) against the root
// public key: the operational certificate checks and the signatures up to
// the root — chip's ValidateCert with kDigitalSignature and kClientAuth
// (VendorIdVerificationClient.cpp:28-49). mattercert's NOC check requires
// serverAuth since the db021da0 lift, as matter.js's VendorIdVerification
// verifies through Noc.verify (VendorIdVerification.ts:228, Noc.ts:148-154
// at 2fc8945be, which notes chip's clientAuth there).
func verifyChain(noc, icac, rootPublicKey []byte) (sigma.PeerIdentity, error) {
	v, err := mattercert.NewVerifier(rootPublicKey)
	if err != nil {
		return sigma.PeerIdentity{}, fmt.Errorf("jcm: root: %w", err)
	}
	if len(icac) == 0 {
		icac = nil
	}
	id, err := v.Verify(noc, icac)
	if err != nil {
		return sigma.PeerIdentity{}, fmt.Errorf("jcm: NOC chain: %w", err)
	}
	return id, nil
}
