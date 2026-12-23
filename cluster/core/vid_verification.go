// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/attestation"
	"thingfabric.dev/go-fabric/store"
)

// The vendor ID verification of a fabric: SetVIDVerificationStatement keeps
// what a fabric's administrator says of its vendor, SignVIDVerificationRequest
// proves with the fabric's operational key that this node is on the fabric.
// Both follow matter.js
// packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:478-524
// at effbe2151; what is signed is secure/attestation's.

// vidStatementSize is the length of a VID Verification Statement.
const vidStatementSize = 85

// handleSetVidVerificationStatement stores the vendor id, the VID
// Verification Statement and the VVSC a request carries on the accessing
// fabric; an empty statement or VVSC clears the stored one. The refusals, in
// their order: no accessing fabric, no field at all, a vendor id that is not
// an operational one, a VVSC on a fabric that has an ICAC, a statement of
// another length. A refused request stores nothing.
//
// The DataVersion advances when a value moved. The fabric is reported as
// changed for every request that was stored: matter.js writes the fabric
// again and announces that, whatever it held
// (packages/protocol/src/fabric/Fabric.ts:245 at effbe2151).
func (o *OperationalCredentials) handleSetVidVerificationStatement(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[opcredsdef.SetVidVerificationStatementRequest](fields)
	if !ok {
		return nil, fmt.Errorf("%w: SetVidVerificationStatementRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	switch {
	case fabric == 0:
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: SetVIDVerificationStatement needs an accessing fabric")
	case req.VendorId == nil && req.VidVerificationStatement == nil && req.Vvsc == nil:
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: SetVIDVerificationStatement without a VendorID, a VIDVerificationStatement and a VVSC")
	case req.VendorId != nil && !isOperationalAdminVendorID(*req.VendorId):
		return nil, spec.Errorf(contract.StatusConstraintError, "core: SetVIDVerificationStatement: invalid VendorID 0x%04X", *req.VendorId)
	}
	moved, err := o.storeVIDData(ctx, fabric, &req)
	if err != nil {
		return nil, err
	}
	if moved {
		o.dataVersion.Bump()
	}
	o.notifyFabricChanged(ctx, fabric)
	return nil, nil
}

// storeVIDData writes req over what the fabric holds and reports whether that
// moved anything. The read, the two checks that need it and the write are one
// step under nocMu: of two requests of one fabric at once the second keeps
// the field only the first one set, and no UpdateNOC replaces the ICAC in
// between (review II, R3-conc-3056). Vendor id and data are one write, on
// the row a pending UpdateNOC would roll back (TC-OPCREDS-3.8 step 24).
func (o *OperationalCredentials) storeVIDData(ctx context.Context, fabric datatype.FabricIndex, req *opcredsdef.SetVidVerificationStatementRequest) (moved bool, err error) {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	if req.Vvsc != nil {
		id, err := o.store.GetIdentity(ctx, fabric)
		if err != nil {
			return false, fmt.Errorf("core: SetVIDVerificationStatement: identity: %w", err)
		}
		if len(id.ICAC) > 0 {
			return false, spec.Errorf(contract.StatusInvalidCommand, "core: SetVIDVerificationStatement: the fabric has an ICAC, so it takes no VVSC")
		}
	}
	held, err := o.store.GetFabric(ctx, fabric)
	if err != nil {
		return false, fmt.Errorf("core: SetVIDVerificationStatement: fabric: %w", err)
	}
	next := store.FabricVendorUpdate{
		VendorID:   req.VendorId,
		SetVIDData: req.VidVerificationStatement != nil || req.Vvsc != nil,
		Statement:  held.VIDVerificationStatement,
		VVSC:       held.VVSC,
	}
	if req.VidVerificationStatement != nil {
		next.Statement = bytes.Clone(*req.VidVerificationStatement)
		if n := len(next.Statement); n != 0 && n != vidStatementSize {
			return false, spec.Errorf(contract.StatusConstraintError, "core: SetVIDVerificationStatement: a statement of %d bytes, want 0 or %d", n, vidStatementSize)
		}
	}
	if req.Vvsc != nil {
		next.VVSC = bytes.Clone(*req.Vvsc)
	}
	if err := o.store.UpdateFabricVendorVerification(ctx, fabric, next); err != nil {
		return false, fmt.Errorf("core: SetVIDVerificationStatement: persist: %w", err)
	}
	return next.VendorID != nil && *next.VendorID != held.VendorID ||
		!bytes.Equal(next.Statement, held.VIDVerificationStatement) || !bytes.Equal(next.VVSC, held.VVSC), nil
}

// handleSignVidVerificationRequest is matter.js signVidVerificationRequest:
// the fabric must exist (ConstraintError); the response signs
// VendorIdVerification.dataToSign with the fabric's operational key.
func (o *OperationalCredentials) handleSignVidVerificationRequest(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[opcredsdef.SignVidVerificationRequestRequest](fields)
	if !ok {
		return nil, fmt.Errorf("%w: SignVidVerificationRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if len(req.ClientChallenge) != attestation.VendorChallengeSize {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: SignVIDVerificationRequest: ClientChallenge must be 32 bytes")
	}
	challenge, err := invokeSessionChallenge(ctx, "SignVIDVerificationRequest")
	if err != nil {
		return nil, err
	}
	fabric, err := o.store.GetFabric(ctx, req.FabricIndex)
	switch {
	case errors.Is(err, store.ErrFabricNotFound):
		// ConstraintError only for a fabric that does not exist: matter.js
		// OperationalCredentialsServer.ts:485-488 at effbe2151
		// (!fabrics.has(fabricIndex)); chip FabricTable.cpp:2228-2229 and
		// OperationalCredentialsCluster.cpp:922-925 at 043d5633.
		return nil, spec.Errorf(contract.StatusConstraintError, "core: SignVIDVerificationRequest: fabric %d does not exist", req.FabricIndex)
	case err != nil:
		// Any other store error — the read failed, the fabric may exist —
		// is the command's FAILURE, as chip reports every other failure
		// (OperationalCredentialsCluster.cpp:927-931 at 043d5633) and as
		// UpdateNOC and UpdateFabricLabel answer it (opcredsFabricReadFailure;
		// R3-err-3053). FAILURE whatever the store's error carries:
		// storeFailure keeps a host status in it from the wire (review II,
		// R2-P6-err-1027).
		return nil, spec.Errorf(contract.StatusFailure, "core: SignVIDVerificationRequest on fabric %d: %w", req.FabricIndex, storeFailure(err))
	}
	binding := attestation.VendorBinding{RootPublicKey: fabric.RootPublicKey, FabricID: fabric.FabricID, VendorID: fabric.VendorID}
	tbs, err := binding.ToBeSigned(req.ClientChallenge, challenge, req.FabricIndex, fabric.VIDVerificationStatement)
	if err != nil {
		return nil, fmt.Errorf("core: SignVIDVerificationRequest: %w", err)
	}
	// The fabric's operational key signs in the keystore and never leaves
	// it; attestation.Sign hashes with SHA-256 and checks the signature's
	// shape before it is put on the wire.
	sig, err := attestation.Sign(o.keystore.Signer(req.FabricIndex), tbs)
	if err != nil {
		return nil, fmt.Errorf("core: SignVIDVerificationRequest: sign: %w", err)
	}
	return opcredsdef.SignVidVerificationResponse{FabricIndex: req.FabricIndex, FabricBindingVersion: attestation.FabricBindingVersion, Signature: sig}, nil
}

// invokeAttestationChallengeKey carries the invoking session's
// AttestationChallenge into command handlers.
type invokeAttestationChallengeKey struct{}

// ModuleRequestKey marks invokeAttestationChallengeKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (invokeAttestationChallengeKey) ModuleRequestKey() {}

// WithInvokeAttestationChallenge returns ctx carrying the attestation
// challenge of the session the invoke arrived on (Matter §4.14.2.6,
// matter.js session.attestationChallengeKey); the bridge stamps it when its
// session table can name it. SignVIDVerificationRequest signs over it.
func WithInvokeAttestationChallenge(ctx context.Context, challenge []byte) context.Context {
	return context.WithValue(ctx, invokeAttestationChallengeKey{}, append([]byte(nil), challenge...))
}

// InvokeAttestationChallengeFromContext returns the challenge
// [WithInvokeAttestationChallenge] stamped, or nil.
func InvokeAttestationChallengeFromContext(ctx context.Context) []byte {
	if c, ok := ctx.Value(invokeAttestationChallengeKey{}).([]byte); ok {
		return c
	}
	return nil
}

// invokeSessionChallenge returns the attestation challenge of the session
// the invoke arrived on — the only challenge AttestationRequest, CSRRequest
// and SignVIDVerificationRequest sign over. matter.js signs with the session
// and nothing else: packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:114
// and :149 (`certification.sign(session, …)`), :492
// (`this.context.session.attestationChallengeKey`),
// packages/protocol/src/certificate/DeviceCertification.ts:149 at effbe2151;
// each of the three refuses a context without a secure session first
// (`NodeSession.assert`, OperationalCredentialsServer.ts:106, :127, :483).
// A request whose context names no challenge answers FAILURE: a challenge
// held outside the session would be another session's.
func invokeSessionChallenge(ctx context.Context, command string) ([]byte, error) {
	c := InvokeAttestationChallengeFromContext(ctx)
	if len(c) == 0 {
		return nil, spec.Errorf(contract.StatusFailure, "core: %s: the request carries no session attestation challenge", command)
	}
	return c, nil
}
