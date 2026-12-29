// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math/big"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
)

func vidStatusOf(t *testing.T, err error) contract.Status {
	t.Helper()
	var sc interface{ MatterStatusCode() contract.Status }
	if !errors.As(err, &sc) {
		t.Fatalf("error %v carries no IM status", err)
	}
	return sc.MatterStatusCode()
}

// TestSetVidVerificationStatementParityMatterJS pins matter.js
// setVidVerificationStatement + Fabric.updateVendorVerificationData for the
// accessing fabric: an accessing fabric is required, at least one field,
// a valid VendorID (0..0xFFF4), a statement of 0 or 85 bytes (empty
// clears), a VVSC only without an ICAC; the stored statement and VVSC
// appear in Fabrics and NOCs and the VendorID in Fabrics.
func TestSetVidVerificationStatementParityMatterJS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	_, _, fabricIndex := commissionTestFabric(ctx, t, oc)
	fctx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex, FabricFiltered: true})
	set := func(c context.Context, req opcredsdef.SetVidVerificationStatementRequest) error {
		_, err := oc.MatterInvoke(c, 0x0C, req)
		return err
	}
	if got := vidStatusOf(t, set(ctx, opcredsdef.SetVidVerificationStatementRequest{VendorId: new(datatype.VendorID(1))})); got != contract.StatusUnsupportedAccess {
		t.Errorf("without an accessing fabric: %v, want UnsupportedAccess", got)
	}
	if got := vidStatusOf(t, set(fctx, opcredsdef.SetVidVerificationStatementRequest{})); got != contract.StatusInvalidCommand {
		t.Errorf("no field: %v, want InvalidCommand", got)
	}
	if got := vidStatusOf(t, set(fctx, opcredsdef.SetVidVerificationStatementRequest{VendorId: new(datatype.VendorID(0xFFF5))})); got != contract.StatusConstraintError {
		t.Errorf("VendorID 0xFFF5: %v, want ConstraintError", got)
	}
	if got := vidStatusOf(t, set(fctx, opcredsdef.SetVidVerificationStatementRequest{VendorId: new(datatype.VendorID(0))})); got != contract.StatusConstraintError {
		t.Errorf("the Matter Standard VendorID 0x0000: %v, want ConstraintError (VendorId.isOperational)", got)
	}
	if got := vidStatusOf(t, set(fctx, opcredsdef.SetVidVerificationStatementRequest{VidVerificationStatement: new(make([]byte, 10))})); got != contract.StatusConstraintError {
		t.Errorf("10-byte statement: %v, want ConstraintError", got)
	}
	statement := bytes.Repeat([]byte{0x21}, 85)
	if err := set(fctx, opcredsdef.SetVidVerificationStatementRequest{VendorId: new(datatype.VendorID(0xFFF2)), VidVerificationStatement: new(statement)}); err != nil {
		t.Fatalf("valid statement: %v", err)
	}
	v, _ := oc.MatterRead(fctx, 0x0001)
	fab := v.([]opcredsdef.FabricDescriptorStruct)
	if len(fab) != 1 || !bytes.Equal(octetsOf(fab[0].VidVerificationStatement), statement) || fab[0].VendorId != 0xFFF2 {
		t.Fatalf("Fabrics after the update: %+v", fab)
	}
	id, _ := fs.GetIdentity(ctx, fabricIndex)
	vvscReq := opcredsdef.SetVidVerificationStatementRequest{Vvsc: new([]byte{1, 2, 3})}
	if len(id.ICAC) > 0 {
		if got := vidStatusOf(t, set(fctx, vvscReq)); got != contract.StatusInvalidCommand {
			t.Errorf("VVSC on a fabric with an ICAC: %v, want InvalidCommand", got)
		}
	} else {
		if err := set(fctx, vvscReq); err != nil {
			t.Fatalf("VVSC: %v", err)
		}
		v, _ := oc.MatterRead(fctx, 0x0000)
		if nocs := v.([]opcredsdef.NOCStruct); len(nocs) != 1 || !bytes.Equal(octetsOf(nocs[0].Vvsc), []byte{1, 2, 3}) {
			t.Fatalf("NOCs after the VVSC: %+v", nocs)
		}
	}
	if err := set(fctx, opcredsdef.SetVidVerificationStatementRequest{VidVerificationStatement: new([]byte{})}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	v, _ = oc.MatterRead(fctx, 0x0001)
	if fab := v.([]opcredsdef.FabricDescriptorStruct); fab[0].VidVerificationStatement != nil {
		t.Fatalf("statement not cleared: %x", fab[0].VidVerificationStatement)
	}
	oc.NotifyFabricRemoved(context.Background(), fabricIndex)
}

// TestSignVidVerificationRequestParityMatterJS pins matter.js
// signVidVerificationRequest: an unknown fabric is ConstraintError; the
// response carries FabricBindingVersion 1 and an ECDSA-P256/SHA-256
// signature by the fabric's operational key over
// VendorIdVerification.dataToSign, with the invoking session's
// attestation challenge.
func TestSignVidVerificationRequestParityMatterJS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	oc, fs := opcredsWithFakeStore(t)
	_, _, fabricIndex := commissionTestFabric(ctx, t, oc)
	clientChallenge := bytes.Repeat([]byte{0xC1}, 32)
	attChallenge := bytes.Repeat([]byte{0xA7}, 16)
	sctx := core.WithInvokeAttestationChallenge(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex, FabricFiltered: true}), attChallenge)

	if _, err := oc.MatterInvoke(sctx, 0x0D, opcredsdef.SignVidVerificationRequestRequest{FabricIndex: 99, ClientChallenge: clientChallenge}); vidStatusOf(t, err) != contract.StatusConstraintError {
		t.Fatalf("unknown fabric: %v, want ConstraintError", err)
	}
	id, _ := fs.GetIdentity(ctx, fabricIndex)
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), id.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	// A fabric's VID Verification Statement ends the signed message.
	for _, statement := range [][]byte{nil, bytes.Repeat([]byte{0x21}, 85)} {
		if statement != nil {
			if _, err := oc.MatterInvoke(sctx, 0x0C, opcredsdef.SetVidVerificationStatementRequest{VidVerificationStatement: new(statement)}); err != nil {
				t.Fatal(err)
			}
		}
		resp, err := oc.MatterInvoke(sctx, 0x0D, opcredsdef.SignVidVerificationRequestRequest{FabricIndex: fabricIndex, ClientChallenge: clientChallenge})
		if err != nil {
			t.Fatal(err)
		}
		r := resp.(opcredsdef.SignVidVerificationResponse)
		if r.FabricIndex != fabricIndex || r.FabricBindingVersion != 1 || len(r.Signature) != 64 {
			t.Fatalf("response %+v", r)
		}
		fabric, _ := fs.GetFabric(ctx, fabricIndex)
		tbs := []byte{1}
		tbs = append(tbs, clientChallenge...)
		tbs = append(tbs, attChallenge...)
		tbs = append(tbs, byte(fabricIndex), 1)
		tbs = append(tbs, fabric.RootPublicKey...)
		tbs = binary.BigEndian.AppendUint64(tbs, uint64(fabric.FabricID))
		tbs = binary.BigEndian.AppendUint16(tbs, uint16(fabric.VendorID))
		tbs = append(tbs, statement...)
		digest := sha256.Sum256(tbs)
		rr, ss := new(big.Int).SetBytes(r.Signature[:32]), new(big.Int).SetBytes(r.Signature[32:])
		if !ecdsa.Verify(&priv.PublicKey, digest[:], rr, ss) {
			t.Fatalf("the signature does not verify over dataToSign with the operational key (statement of %d bytes)", len(statement))
		}
	}
}
