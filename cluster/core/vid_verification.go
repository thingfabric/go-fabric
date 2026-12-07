// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// Vendor ID verification (Matter 1.4.2 §6.4.10, OperationalCredentials
// commands SetVIDVerificationStatement 0x0C and SignVIDVerificationRequest
// 0x0D), ported from matter.js OperationalCredentialsServer
// setVidVerificationStatement / signVidVerificationRequest,
// Fabric.updateVendorVerificationData and VendorIdVerification.dataToSign.

const (
	// vidVerificationStatementSize is matter.js VERIFICATION_STATEMENT_SIZE.
	vidVerificationStatementSize = 85
	// fabricBindingVersion is matter.js FABRIC_BINDING_VERSION
	// (MATTER_CRYPTO_PRIMITIVES_VERSION).
	fabricBindingVersion uint8 = 1
	// vidClientChallengeSize is the ClientChallenge length the schema
	// fixes (octstr, 32).
	vidClientChallengeSize = 32
)

// handleSetVidVerificationStatement is matter.js setVidVerificationStatement
// with Fabric.updateVendorVerificationData, for the accessing fabric: at
// least one field (InvalidCommand), an operational VendorID (ConstraintError), a
// VVSC only on a fabric without ICAC (InvalidCommand), a statement of 0
// (clears) or 85 bytes (ConstraintError otherwise), an empty VVSC clears.
func (o *OperationalCredentials) handleSetVidVerificationStatement(ctx context.Context, fields any) (any, error) {
	req, ok := setVidVerificationStatementRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: SetVidVerificationStatementRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric()
	if fabricIndex == 0 {
		return nil, opcredsUnsupportedAccessErr{"core: SetVIDVerificationStatement needs an accessing fabric"}
	}
	if !req.HasVendorID && !req.HasVidVerificationStatement && !req.HasVvsc {
		return nil, opcredsInvalidCommandErr{"core: SetVIDVerificationStatement: at least one of VendorID, VIDVerificationStatement or VVSC must be provided"}
	}
	// The VendorID must be operational — valid and not the Matter Standard
	// vendor ID 0x0000 — not merely valid. Mirrors matter.js b25ed960
	// packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:518-520
	// (`if (vendorId !== undefined && !VendorId.isOperational(vendorId))
	// throw new StatusResponse.ConstraintErrorError(…)`) with
	// packages/types/src/datatype/VendorId.ts:44 isOperational (`v !== 0 &&
	// isValid(v)`, isValid being 0..0xFFF4 at :21-26), which is
	// isOperationalAdminVendorID.
	if req.HasVendorID && !isOperationalAdminVendorID(req.VendorID) {
		return nil, opcredsConstraintErr{msg: fmt.Sprintf("core: SetVIDVerificationStatement: invalid VendorID 0x%04X", req.VendorID)}
	}
	if err := o.storeVIDData(ctx, fabricIndex, &req); err != nil {
		return nil, err
	}
	o.dataVersion.Bump()
	// The fabric changed: matter.js Fabric.updateVendorVerificationData
	// persists it and the node reports an "updated" fabric (Fabric.ts:210-246
	// and OperationalCredentialsServer.ts:523 at db91886c;
	// FabricManager.ts:265-275 at b25ed960). The hook runs after nocMu is
	// released.
	o.notifyFabricChanged(ctx, fabricIndex)
	return nil, nil
}

// storeVIDData is SetVIDVerificationStatement's read of the fabric — its
// ICAC for a VVSC, its stored VID data — and its write, as one step under
// nocMu: of two commands of one fabric at once, the second reads what the
// first one wrote, so a field only one of them sets is not overwritten
// with the value the other read before it (review II, R3-conc-3056), and
// an UpdateNOC that replaces the ICAC does not land between the check and
// the write. matter.js runs the handler on one thread
// (OperationalCredentialsServer.ts:505-524 at db91886c).
func (o *OperationalCredentials) storeVIDData(ctx context.Context, fabricIndex datatype.FabricIndex, req *setVidVerificationStatementRequest) error {
	o.nocMu.Lock()
	defer o.nocMu.Unlock()
	if req.HasVvsc {
		id, err := o.store.GetIdentity(ctx, fabricIndex)
		if err != nil {
			return fmt.Errorf("core: SetVIDVerificationStatement: identity: %w", err)
		}
		if len(id.ICAC) > 0 {
			return opcredsInvalidCommandErr{"core: SetVIDVerificationStatement: a VVSC is only allowed without an ICAC"}
		}
	}
	fab, err := o.store.GetFabric(ctx, fabricIndex)
	if err != nil {
		return fmt.Errorf("core: SetVIDVerificationStatement: fabric: %w", err)
	}
	d := vidData{statement: fab.VIDVerificationStatement, vvsc: fab.VVSC}
	if req.HasVidVerificationStatement {
		switch len(req.VidVerificationStatement) {
		case 0:
			d.statement = nil
		case vidVerificationStatementSize:
			d.statement = append([]byte(nil), req.VidVerificationStatement...)
		default:
			return opcredsConstraintErr{msg: "core: SetVIDVerificationStatement: the statement must be 0 or 85 bytes long"}
		}
	}
	if req.HasVvsc {
		d.vvsc = nil
		if len(req.Vvsc) > 0 {
			d.vvsc = append([]byte(nil), req.Vvsc...)
		}
	}
	// The data is part of the fabric row (store.Fabrics
	// UpdateFabricVendorVerification): on a row a pending UpdateNOC marked,
	// it belongs to that update and leaves with its rollback (TC-OPCREDS-3.8
	// step 24). The vendor id and the data land in one write, so a refused
	// write changes neither.
	u := store.FabricVendorUpdate{SetVIDData: req.HasVidVerificationStatement || req.HasVvsc, Statement: d.statement, VVSC: d.vvsc}
	if req.HasVendorID {
		u.VendorID = &req.VendorID
	}
	if u.VendorID != nil || u.SetVIDData {
		if err := o.store.UpdateFabricVendorVerification(ctx, fabricIndex, u); err != nil {
			return fmt.Errorf("core: SetVIDVerificationStatement: persist: %w", err)
		}
	}
	return nil
}

// handleSignVidVerificationRequest is matter.js signVidVerificationRequest:
// the fabric must exist (ConstraintError); the response signs
// VendorIdVerification.dataToSign with the fabric's operational key.
func (o *OperationalCredentials) handleSignVidVerificationRequest(ctx context.Context, fields any) (any, error) {
	req, ok := signVidVerificationRequestFrom(fields)
	if !ok {
		return nil, fmt.Errorf("%w: SignVidVerificationRequest expected, got %T", errOpcredsInvalidArg, fields)
	}
	if len(req.ClientChallenge) != vidClientChallengeSize {
		return nil, opcredsConstraintErr{msg: "core: SignVIDVerificationRequest: ClientChallenge must be 32 bytes"}
	}
	challenge, err := invokeSessionChallenge(ctx, "SignVIDVerificationRequest")
	if err != nil {
		return nil, err
	}
	fabric, err := o.store.GetFabric(ctx, req.FabricIndex)
	switch {
	case errors.Is(err, store.ErrFabricNotFound):
		// ConstraintError only for a fabric that does not exist: matter.js
		// OperationalCredentialsServer.ts:485-488 at db91886c
		// (!fabrics.has(fabricIndex)); chip FabricTable.cpp:2228-2229 and
		// OperationalCredentialsCluster.cpp:922-925 at 6170af84.
		return nil, opcredsConstraintErr{msg: fmt.Sprintf("core: SignVIDVerificationRequest: fabric %d does not exist", req.FabricIndex)}
	case err != nil:
		// Any other store error — the read failed, the fabric may exist —
		// is the command's FAILURE, as chip reports every other failure
		// (OperationalCredentialsCluster.cpp:927-931 at 6170af84) and as
		// UpdateNOC and UpdateFabricLabel answer it (opcredsFabricReadFailure;
		// R3-err-3053).
		return nil, spec.Errorf(im.StatusFailure, "core: SignVIDVerificationRequest on fabric %d: %v", req.FabricIndex, err)
	}
	id, err := o.store.GetIdentity(ctx, req.FabricIndex)
	if err != nil {
		return nil, fmt.Errorf("core: SignVIDVerificationRequest: identity: %w", err)
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), id.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("core: SignVIDVerificationRequest: operational key: %w", err)
	}
	tbs := vidVerificationTBS(req.ClientChallenge, challenge, req.FabricIndex, fabric.RootPublicKey, fabric.FabricID, fabric.VendorID,
		fabric.VIDVerificationStatement)
	digest := sha256.Sum256(tbs)
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		return nil, fmt.Errorf("core: SignVIDVerificationRequest: sign: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return SignVidVerificationResponse{FabricIndex: req.FabricIndex, FabricBindingVersion: fabricBindingVersion, Signature: sig}, nil
}

// vidVerificationTBS is matter.js VendorIdVerification.dataToSign (big
// endian): version || clientChallenge || attestationChallenge ||
// fabricIndex || the fabric binding message (version || root public key
// || fabric id || vendor id) || the statement, when set.
func vidVerificationTBS(clientChallenge, attChallenge []byte, fabricIndex datatype.FabricIndex, rootPublicKey []byte, fabricID datatype.FabricID, vendorID datatype.VendorID, statement []byte) []byte {
	out := make([]byte, 0, 1+len(clientChallenge)+len(attChallenge)+1+1+len(rootPublicKey)+8+2+len(statement))
	out = append(out, fabricBindingVersion)
	out = append(out, clientChallenge...)
	out = append(out, attChallenge...)
	out = append(out, byte(fabricIndex), fabricBindingVersion)
	out = append(out, rootPublicKey...)
	out = binary.BigEndian.AppendUint64(out, uint64(fabricID))
	out = binary.BigEndian.AppendUint16(out, uint16(vendorID))
	return append(out, statement...)
}

type opcredsUnsupportedAccessErr struct{ msg string }

func (e opcredsUnsupportedAccessErr) Error() string { return e.msg }

func (opcredsUnsupportedAccessErr) MatterStatusCode() im.StatusCode {
	return im.StatusUnsupportedAccess
}

// invokeAttestationChallengeKey carries the invoking session's
// AttestationChallenge into command handlers.
type invokeAttestationChallengeKey struct{}

// WithInvokeAttestationChallenge returns ctx carrying the attestation
// challenge of the session the invoke arrived on (Matter §4.13.2.6,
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
// and nothing else: packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:113
// and :148 (`certification.sign(session, …)`), :491
// (`this.context.session.attestationChallengeKey`),
// packages/protocol/src/certificate/DeviceCertification.ts:149 at db021da0;
// each of the three refuses a context without a secure session first
// (`NodeSession.assert`, OperationalCredentialsServer.ts:105, :126, :482).
// A request whose context names no challenge answers FAILURE: a challenge
// held outside the session would be another session's.
func invokeSessionChallenge(ctx context.Context, command string) ([]byte, error) {
	c := InvokeAttestationChallengeFromContext(ctx)
	if len(c) == 0 {
		return nil, spec.Errorf(im.StatusFailure, "core: %s: the request carries no session attestation challenge", command)
	}
	return c, nil
}
