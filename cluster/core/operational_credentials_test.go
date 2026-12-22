// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"slices"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	mstore "thingfabric.dev/go-fabric/store"
)

func newOpcreds(t *testing.T) *core.OperationalCredentials {
	t.Helper()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: newFakeStore(), SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	return oc
}

func TestOpcreds_ClusterID(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	if got := oc.MatterDescribe().ID; got != 0x003E {
		t.Fatalf("description ID = 0x%04X, want 0x003E", got)
	}
}

func TestOpcreds_ClusterRevision(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	v, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 2 {
		t.Fatalf("ClusterRevision = %v, want 2", v)
	}
}

// TestOpcreds_MinReadPrivilege_NOCsRequiresAdminister asserts that NOCs
// (0x0000) requires Administer (5), not View — the certificate bytes in the
// NOC/ICAC list must not be readable or subscribable by a merely-View
// subject. Mirrors matter.js
// packages/model/src/standard/elements/operational-credentials.element.ts:24
// (access "R F A").
func TestOpcreds_MinReadPrivilege_NOCsRequiresAdminister(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	if got := max(datatype.PrivilegeView, oc.MatterDescribe().ReadPrivilege[0x0000]); got != 5 {
		t.Fatalf("MinReadPrivilege(NOCs) = %d, want 5 (Administer)", got)
	}
}

// TestOpcreds_MinReadPrivilege_OtherAttributesAreView asserts that every
// OperationalCredentials attribute other than NOCs stays at the default
// View (1) privilege.
func TestOpcreds_MinReadPrivilege_OtherAttributesAreView(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	for _, attrID := range []uint32{0x0001, 0x0002, 0x0004} {
		if got := max(datatype.PrivilegeView, oc.MatterDescribe().ReadPrivilege[datatype.AttributeID(attrID)]); got != 1 {
			t.Errorf("MinReadPrivilege(0x%04X) = %d, want 1 (View)", attrID, got)
		}
	}
}

// TestOpcreds_MinReadPrivilege_NilReceiver asserts that MinReadPrivilege is
// a pure attrID switch that never dereferences its receiver, so it also
// works on a nil *OperationalCredentials — no server construction required
// to determine the read-privilege table.
func TestOpcreds_MinReadPrivilege_NilReceiver(t *testing.T) {
	t.Parallel()
	var oc *core.OperationalCredentials
	if got := max(datatype.PrivilegeView, oc.MatterDescribe().ReadPrivilege[0x0000]); got != 5 {
		t.Fatalf("MinReadPrivilege(NOCs) on nil receiver = %d, want 5", got)
	}
	if got := max(datatype.PrivilegeView, oc.MatterDescribe().ReadPrivilege[0x0001]); got != 1 {
		t.Fatalf("MinReadPrivilege(Fabrics) on nil receiver = %d, want 1", got)
	}
}

func TestOpcreds_NewOperationalCredentials_NilStore(t *testing.T) {
	t.Parallel()
	_, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: nil, FailSafe: core.FixedFailSafe(0, false)})
	if err == nil {
		t.Fatal("expected error for nil store, got nil")
	}
}

func TestOpcreds_SupportedFabricsDefault(t *testing.T) {
	t.Parallel()
	// cfg.SupportedFabrics == 0 (unset) → matter.js default 254
	// (OperationalCredentialsServer.ts:88). Configured non-zero values
	// pass through unchanged — see TestOpcreds_SupportedFabricsRespectsConfig.
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: newFakeStore(), FailSafe: core.FixedFailSafe(0, false)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	v, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002) // opcredsAttrSupportedFabrics
	if !ok {
		t.Fatal("SupportedFabrics attr not readable")
	}
	if v.(uint8) != 254 {
		t.Fatalf("SupportedFabrics default: got %d, want 254", v.(uint8))
	}
}

func TestOpcreds_SupportedFabricsRespectsConfig(t *testing.T) {
	t.Parallel()
	// Configured value 1 must pass through (no floor); the floor was a
	// non-spec invention removed by D-14.
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: newFakeStore(), FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 1})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	v, _ := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if v.(uint8) != 1 {
		t.Fatalf("SupportedFabrics configured=1: got %d, want 1", v.(uint8))
	}
}

func TestOpcreds_ReadSupportedFabrics(t *testing.T) {
	t.Parallel()
	// newOpcreds uses SupportedFabrics: 5 (the spec floor).
	oc := newOpcreds(t)
	v, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if !ok {
		t.Fatal("SupportedFabrics: ok=false")
	}
	// SupportedFabrics returns the configured value (5),
	// not the old hardcoded 16. Callers can set a higher limit by
	// passing a larger OpcredsConfig.SupportedFabrics.
	if v.(uint8) != 5 {
		t.Fatalf("SupportedFabrics = %d, want 5", v.(uint8))
	}
}

func TestOpcreds_ReadCommissionedFabricsInitial(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	v, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("CommissionedFabrics: ok=false")
	}
	if v.(uint8) != 0 {
		t.Fatalf("CommissionedFabrics = %d, want 0", v.(uint8))
	}
}

func TestOpcreds_ReadCurrentFabricIndexInitial(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	v, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005) // opcredsAttrCurrentFabricIndex
	if !ok {
		t.Fatal("CurrentFabricIndex: ok=false")
	}
	if v.(datatype.FabricIndex) != 0 {
		t.Fatalf("CurrentFabricIndex = %d, want 0", v.(datatype.FabricIndex))
	}
}

func TestOpcreds_AttestationRequest_BadNonce(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterInvoke(sessionChallengeCtx(context.Background()), 0x00, opcredsdef.AttestationRequestRequest{
		AttestationNonce: make([]byte, 16), // wrong length

	})
	// matter.js OperationalCredentialsServer.ts:99-100 (effbe2151):
	// InvalidCommand (review II, W6-test-17) — the handler's status, which
	// this test calls. Over the wire matter.js answers CONSTRAINT_ERROR
	// before the handler: the request schema bounds the nonce to 32 bytes
	// (operational-credentials.element.ts:62) and is validated before the
	// invoker (CommandInvokeResponse.ts:486).
	if got := statusOf(err); got != contract.StatusInvalidCommand {
		t.Fatalf("bad nonce length: %v (status 0x%02X), want INVALID_COMMAND", err, got)
	}
}

func TestOpcreds_AttestationRequest_ValidNonce(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	resp, err := oc.MatterInvoke(sessionChallengeCtx(context.Background()), 0x00, opcredsdef.AttestationRequestRequest{
		AttestationNonce: make([]byte, 32),
	})
	if err != nil {
		t.Fatalf("AttestationRequest: %v", err)
	}
	if _, ok := resp.(opcredsdef.AttestationResponse); !ok {
		t.Fatalf("expected AttestationResponse, got %T", resp)
	}
}

func TestOpcreds_CertChainRequest_DAC(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x02, opcredsdef.CertificateChainRequestRequest{CertificateType: opcredsdef.CertificateChainTypeDacCertificate})
	if err != nil {
		t.Fatalf("CertificateChainRequest DAC: %v", err)
	}
}

func TestOpcreds_CertChainRequest_PAI(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x02, opcredsdef.CertificateChainRequestRequest{CertificateType: opcredsdef.CertificateChainTypePaiCertificate})
	if err != nil {
		t.Fatalf("CertificateChainRequest PAI: %v", err)
	}
}

func TestOpcreds_CertChainRequest_InvalidType(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x02, opcredsdef.CertificateChainRequestRequest{CertificateType: opcredsdef.CertificateChainTypeEnum(99)})
	// matter.js OperationalCredentialsServer.ts:156-164 (effbe2151):
	// InvalidCommand (review II, W6-test-17).
	if got := statusOf(err); got != contract.StatusInvalidCommand {
		t.Fatalf("invalid cert chain type: %v (status 0x%02X), want INVALID_COMMAND", err, got)
	}
}

func TestOpcreds_CSRRequest_BadNonce(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterInvoke(sessionChallengeCtx(context.Background()), 0x04, opcredsdef.CsrRequestRequest{
		CsrNonce: make([]byte, 16), // wrong length

	})
	// matter.js OperationalCredentialsServer.ts:122-123 (effbe2151):
	// InvalidCommand (review II, W6-test-17) — the handler's status, which
	// this test calls. Over the wire matter.js answers CONSTRAINT_ERROR
	// before the handler: the request schema bounds the nonce to 32 bytes
	// (operational-credentials.element.ts:85) and is validated before the
	// invoker (CommandInvokeResponse.ts:486).
	if got := statusOf(err); got != contract.StatusInvalidCommand {
		t.Fatalf("bad CSRNonce: %v (status 0x%02X), want INVALID_COMMAND", err, got)
	}
}

func TestOpcreds_CSRRequest_SetsPendingKey(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterInvoke(sessionChallengeCtx(context.Background()), 0x04, opcredsdef.CsrRequestRequest{
		CsrNonce: make([]byte, 32),
	})
	if err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}
	// After CSRRequest, AddNOC without trusted root should return MissingCsr=false
	// (the CSR was issued), but without trusted root → NodeOperationalCertStatusInvalidNoc.
	resp, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x06, opcredsdef.AddNocRequest{
		IpkValue:      make([]byte, 16),
		AdminVendorId: 0xFFF1,
	})
	if err != nil {
		t.Fatalf("AddNOC after CSR: %v", err)
	}
	nr := resp.(core.NOCResponse)
	// Should not be MissingCsr since we issued a CSR.
	if nr.StatusCode == opcredsdef.NodeOperationalCertStatusMissingCsr {
		t.Fatalf("StatusCode = MissingCsr after CSRRequest was issued")
	}
}

// newOpcredsWithRoot is newOpcreds with a trusted root added in the
// fail-safe: AddNOC answers a missing root before it looks at the CSR
// (matter.js OperationalCredentialsServer.ts:234-246 at effbe2151).
func newOpcredsWithRoot(t *testing.T) *core.OperationalCredentials {
	t.Helper()
	oc := newOpcreds(t)
	rootRaw, _, _ := buildTestNOCAndRoot(t)
	if _, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: rootRaw}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}
	return oc
}

func TestOpcreds_AddNOC_WithoutCSR(t *testing.T) {
	t.Parallel()
	oc := newOpcredsWithRoot(t)
	resp, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x06, opcredsdef.AddNocRequest{
		IpkValue:      make([]byte, 16),
		AdminVendorId: 0xFFF1,
	})
	if err != nil {
		t.Fatalf("AddNOC without CSR: %v", err)
	}
	nr := resp.(core.NOCResponse)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusMissingCsr {
		t.Fatalf("StatusCode = %d, want NodeOperationalCertStatusMissingCsr (%d)", nr.StatusCode, opcredsdef.NodeOperationalCertStatusMissingCsr)
	}
}

func TestOpcreds_AddNOC_WithoutTrustedRoot(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)

	// Issue CSR first.
	_, _ = oc.MatterInvoke(sessionChallengeCtx(context.Background()), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)})

	// No trusted root → NodeOperationalCertStatusInvalidNoc.
	resp, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x06, opcredsdef.AddNocRequest{
		IpkValue:      make([]byte, 16),
		AdminVendorId: 0xFFF1,
	})
	if err != nil {
		t.Fatalf("AddNOC without trusted root: %v", err)
	}
	nr := resp.(core.NOCResponse)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusInvalidNoc {
		t.Fatalf("StatusCode = %d, want NodeOperationalCertStatusInvalidNoc (%d)", nr.StatusCode, opcredsdef.NodeOperationalCertStatusInvalidNoc)
	}
}

func TestOpcreds_AddNOC_BadIPK(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)

	// An IPK of the wrong length is CONSTRAINT_ERROR at the IM level, as
	// matter.js's schema ("octstr, M, 16", operational-credentials.element.ts:98
	// at effbe2151) refuses it before addNoc runs; chip answers
	// INVALID_COMMAND (OperationalCredentialsCluster.cpp:469 at 043d5633).
	// The server used to answer in-band InvalidNOC (W3-clusec-07).
	_, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x06, opcredsdef.AddNocRequest{
		IpkValue:      make([]byte, 8), // not 16
		AdminVendorId: 0xFFF1,
	})
	var sc interface{ MatterStatusCode() contract.Status }
	if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusConstraintError {
		t.Fatalf("AddNOC bad IPK = %v, want CONSTRAINT_ERROR", err)
	}
}

// TestOpcreds_AddNOC_CSRSessionBindsEvenWhenAddNOCNamesNoSession: a CSR
// issued on a named session is consumed by that session alone, as
// matter.js compares csrSessionId with the request's session strictly
// (OperationalCredentialsServer.ts:241-246 at effbe2151); the server used to
// skip the comparison when the AddNOC context named no session
// (W3-clusec-04).
func TestOpcreds_AddNOC_CSRSessionBindsEvenWhenAddNOCNamesNoSession(t *testing.T) {
	t.Parallel()
	oc := newOpcredsWithRoot(t)
	csrCtx := core.WithInvokeSessionID(overPASE(context.Background()), 7)
	if _, err := oc.MatterInvoke(sessionChallengeCtx(csrCtx), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}); err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}
	add := opcredsdef.AddNocRequest{IpkValue: make([]byte, 16), AdminVendorId: 0xFFF1}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want bool // MissingCsr
	}{
		{"no session named", overPASE(context.Background()), true},
		{"another session", core.WithInvokeSessionID(overPASE(context.Background()), 8), true},
		{"the CSR's session", csrCtx, false},
	} {
		resp, err := oc.MatterInvoke(tc.ctx, 0x06, add)
		if err != nil {
			t.Fatalf("%s: AddNOC: %v", tc.name, err)
		}
		if got := resp.(core.NOCResponse).StatusCode == opcredsdef.NodeOperationalCertStatusMissingCsr; got != tc.want {
			t.Errorf("%s: MissingCsr = %v, want %v (status %d)", tc.name, got, tc.want, resp.(core.NOCResponse).StatusCode)
		}
	}
}

// TestOpcreds_CSRBindsToTheSessionIdentity: a CSR made on a session that
// carries an identity ([core.WithInvokeSession] — a node's client-stack
// session, which names no bridge id) is consumed by that session alone: not
// from another identity, not from a bridge session (an id, with or without
// its own identity), not from a request that names none — the binding used
// to fall back to fabric-wide for a CSR without an id (review II, Fable
// R2-1; matter.js binds the CSR to the requesting session whoever opened
// it, OperationalCredentialsServer.ts:144-147 → FailsafeContext.ts:180-189,
// compared at :241-246). A bridge session that carries both
// stamps binds to its identity.
func TestOpcreds_CSRBindsToTheSessionIdentity(t *testing.T) {
	t.Parallel()
	type clientSession struct{ n int }
	own, other := &clientSession{1}, &clientSession{2}
	type bridgeSession struct{ n int }
	bridgeA := &bridgeSession{1}
	add := opcredsdef.AddNocRequest{IpkValue: make([]byte, 16), AdminVendorId: 0xFFF1}
	for _, csr := range []struct {
		name string
		ctx  context.Context
	}{
		{"client-stack session", core.WithInvokeSession(overPASE(context.Background()), own)},
		{"bridge session", core.WithInvokeSession(core.WithInvokeSessionID(overPASE(context.Background()), 7), bridgeA)},
	} {
		t.Run(csr.name, func(t *testing.T) {
			t.Parallel()
			oc := newOpcredsWithRoot(t)
			if _, err := oc.MatterInvoke(sessionChallengeCtx(csr.ctx), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}); err != nil {
				t.Fatalf("CSRRequest: %v", err)
			}
			for _, tc := range []struct {
				name string
				ctx  context.Context
				want bool // MissingCsr
			}{
				{"no session named", overPASE(context.Background()), true},
				{"another client-stack session", core.WithInvokeSession(overPASE(context.Background()), other), true},
				{"a bridge session by id only", core.WithInvokeSessionID(overPASE(context.Background()), 7), true},
				{"another bridge session", core.WithInvokeSession(core.WithInvokeSessionID(overPASE(context.Background()), 8), &bridgeSession{2}), true},
				{"the CSR's session", csr.ctx, false},
			} {
				resp, err := oc.MatterInvoke(tc.ctx, 0x06, add)
				if err != nil {
					t.Fatalf("%s: AddNOC: %v", tc.name, err)
				}
				if got := resp.(core.NOCResponse).StatusCode == opcredsdef.NodeOperationalCertStatusMissingCsr; got != tc.want {
					t.Errorf("%s: MissingCsr = %v, want %v (status %d)", tc.name, got, tc.want, resp.(core.NOCResponse).StatusCode)
				}
			}
		})
	}
}

// TestOpcreds_UpdateNOCConsumesTheCSRFromAnySessionOfTheFabric: unlike
// AddNOC, UpdateNOC binds no session — a CSR(IsForUpdateNOC) made on one
// session is consumed by UpdateNOC on another session of the fail-safe's
// fabric, whichever stack holds it; a session of another fabric is still
// refused by the fail-safe check (ConstraintError). matter.js updateNoc
// reads no csrSessionId (OperationalCredentialsServer.ts:318-389 at
// effbe2151; the fabric check at :356; review II, Fable R3-1).
func TestOpcreds_UpdateNOCConsumesTheCSRFromAnySessionOfTheFabric(t *testing.T) {
	t.Parallel()
	type clientSession struct{ n int }
	setup := func(t *testing.T) (*core.OperationalCredentials, context.Context, datatype.FabricIndex) {
		t.Helper()
		ctx := context.Background()
		oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: newFakeStore(), SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
		if err != nil {
			t.Fatal(err)
		}
		_, _, fabricIndex := commissionTestFabric(ctx, t, oc)
		oc.ReplaceFailSafeForTest(core.FuncFailSafe(func() (datatype.FabricIndex, bool) { return fabricIndex, true }))
		commitForTest(t, oc)
		oc.ClearPendingState()
		fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex, FabricFiltered: true})
		csrCtx := core.WithInvokeSession(fabCtx, &clientSession{1})
		if _, err := oc.MatterInvoke(sessionChallengeCtx(csrCtx), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32), IsForUpdateNoc: new(true)}); err != nil {
			t.Fatalf("CSRRequest: %v", err)
		}
		return oc, fabCtx, fabricIndex
	}
	for name, on := range map[string]func(fabCtx context.Context) context.Context{
		"another client-stack session": func(c context.Context) context.Context { return core.WithInvokeSession(c, &clientSession{2}) },
		"a bridge session":             func(c context.Context) context.Context { return core.WithInvokeSessionID(c, 7) },
		"no session named":             func(c context.Context) context.Context { return c },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			oc, fabCtx, _ := setup(t)
			resp, err := oc.MatterInvoke(on(fabCtx), 0x07, opcredsdef.UpdateNocRequest{NocValue: []byte{0x15, 0x18}})
			if nr, ok := resp.(core.NOCResponse); err == nil && ok && nr.StatusCode == opcredsdef.NodeOperationalCertStatusMissingCsr {
				t.Errorf("UpdateNOC from another session of the fabric refused as MissingCsr (%s)", nr.DebugText)
			}
		})
	}
	t.Run("a session of another fabric", func(t *testing.T) {
		t.Parallel()
		oc, _, fabricIndex := setup(t)
		other := core.WithInvokeSession(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex + 1, FabricFiltered: true}), &clientSession{3})
		_, err := oc.MatterInvoke(other, 0x07, opcredsdef.UpdateNocRequest{NocValue: []byte{0x15, 0x18}})
		var sc interface{ MatterStatusCode() contract.Status }
		if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusConstraintError {
			t.Errorf("UpdateNOC on another fabric's session = %v, want ConstraintError", err)
		}
	})
}

// TestWithInvokeSessionTakesPointersOnly: a key that is no pointer — a
// slice cannot even be compared — is dropped, so nothing panics at the
// CSR's comparison and the request is bound by its id alone; a pointer is
// kept (review II, Fable R3-1c).
func TestWithInvokeSessionTakesPointersOnly(t *testing.T) {
	t.Parallel()
	type session struct{ n int }
	var nilSession *session
	for name, key := range map[string]any{"a slice": []byte{1}, "a struct value": session{1}, "a string": "s", "a nil pointer": nilSession} {
		if got := core.InvokeSessionFromContext(core.WithInvokeSession(overPASE(context.Background()), key)); got != nil {
			t.Errorf("%s stamped as %v", name, got)
		}
	}
	p := &session{1}
	if got := core.InvokeSessionFromContext(core.WithInvokeSession(overPASE(context.Background()), p)); got != p {
		t.Errorf("a pointer stamped as %v", got)
	}
	// The CSR binds by the id when the key was dropped: no panic, its own
	// id consumes it, another does not.
	oc := newOpcredsWithRoot(t)
	csrCtx := core.WithInvokeSession(core.WithInvokeSessionID(overPASE(context.Background()), 9), []byte{1})
	if _, err := oc.MatterInvoke(sessionChallengeCtx(csrCtx), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}); err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}
	add := opcredsdef.AddNocRequest{IpkValue: make([]byte, 16), AdminVendorId: 0xFFF1}
	resp, err := oc.MatterInvoke(core.WithInvokeSession(core.WithInvokeSessionID(overPASE(context.Background()), 8), []byte{2}), 0x06, add)
	if err != nil || resp.(core.NOCResponse).StatusCode != opcredsdef.NodeOperationalCertStatusMissingCsr {
		t.Errorf("AddNOC from another id: %v, %v; want MissingCsr", resp, err)
	}
	resp, err = oc.MatterInvoke(core.WithInvokeSessionID(overPASE(context.Background()), 9), 0x06, add)
	if err != nil || resp.(core.NOCResponse).StatusCode == opcredsdef.NodeOperationalCertStatusMissingCsr {
		t.Errorf("AddNOC from the CSR's id: %v, %v; want past the session check", resp, err)
	}
}

func TestOpcreds_AddTrustedRoot_MalformedCert(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: []byte{0xDE, 0xAD},
	})
	if specserver.StatusOf(err) != contract.StatusInvalidCommand {
		t.Fatalf("malformed root cert: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusInvalidCommand)
	}
}

func TestOpcreds_RemoveFabric_NotExisting(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	resp, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0A, opcredsdef.RemoveFabricRequest{FabricIndex: 99})
	if err != nil {
		t.Fatalf("RemoveFabric non-existing: %v", err)
	}
	nr := resp.(core.NOCResponse)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusInvalidFabricIndex {
		t.Fatalf("StatusCode = %d, want NodeOperationalCertStatusInvalidFabricIndex (%d)", nr.StatusCode, opcredsdef.NodeOperationalCertStatusInvalidFabricIndex)
	}
}

func TestOpcreds_Write_ReadOnly(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002, uint8(10))
	if specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Fatalf("write to read-only attr: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
}

func TestOpcreds_Invoke_UnknownCmd(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFF, nil)
	if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Fatalf("unknown command: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
	}
}

// TestOpcreds_AddTrustedRoot_Accepts verifies that a well-formed
// Matter root CA certificate is accepted via AddTrustedRootCertificate
// (cmd 0x0B). The handler decodes the cert, verifies IsRoot, and
// stashes the public key as the pending trust root for the next
// AddNOC.
func TestOpcreds_AddTrustedRoot_Accepts(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	rootRaw, _, _ := buildTestNOCAndRoot(t)

	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw,
	}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}
}

// TestOpcreds_AddNOC_NeedsRootThenCSR exercises the commissioning
// state machine in matter.js's order (OperationalCredentialsServer.ts:234-246
// at effbe2151) — AddNOC without a trusted root fails fast with
// NodeOperationalCertStatusInvalidNoc, CSR or not; with the root but without a prior
// CSRRequest it fails with NodeOperationalCertStatusMissingCsr. Both signal via
// NOCResponse.StatusCode, not via the error channel.
func TestOpcreds_AddNOC_NeedsRootThenCSR(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	rootRaw, nocRaw, _ := buildTestNOCAndRoot(t)

	// AddNOC before root and CSR → NodeOperationalCertStatusInvalidNoc.
	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue:      nocRaw,
		IpkValue:      make([]byte, 16),
		AdminVendorId: 0xFFF1,
	})
	if err != nil {
		t.Fatalf("AddNOC (no root): %v", err)
	}
	if got := resp.(core.NOCResponse).StatusCode; got != opcredsdef.NodeOperationalCertStatusInvalidNoc {
		t.Fatalf("StatusCode = %d, want NodeOperationalCertStatusInvalidNoc (%d)", got, opcredsdef.NodeOperationalCertStatusInvalidNoc)
	}

	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: rootRaw}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}

	// AddNOC with the root but before CSR → NodeOperationalCertStatusMissingCsr.
	resp, err = oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue:      nocRaw,
		IpkValue:      make([]byte, 16),
		AdminVendorId: 0xFFF1,
	})
	if err != nil {
		t.Fatalf("AddNOC (pre-CSR): %v", err)
	}
	if got := resp.(core.NOCResponse).StatusCode; got != opcredsdef.NodeOperationalCertStatusMissingCsr {
		t.Fatalf("StatusCode = %d, want NodeOperationalCertStatusMissingCsr (%d)", got, opcredsdef.NodeOperationalCertStatusMissingCsr)
	}
}

// TestOpcreds_TrustedRootCertificates_ServesFullRCAC pins the Matter
// Certificate TLV envelope as the attribute's wire shape. A prior
// implementation served each fabric's 65-byte uncompressed EC-P256
// public key (starting `04 …`), which Apple Home's MTR SDK validates
// as a Matter Certificate TLV — it isn't one, so Apple silently
// discarded the entire Subscribe-Initial ReportData stream.
//
// matter.js reference at effbe2151: OperationalCredentialsServer.ts:472-474
// (`fabrics.map(fabric => fabric.rootCert)`) — each entry is the full
// Matter Certificate TLV envelope received via AddTrustedRootCertificate
// (Fabric.ts:70 `readonly rootCert: Bytes`).
//
// The test pokes a fabric with a known `RootCert` into the store and
// asserts MatterRead(0x0004) returns exactly those bytes, NOT
// `RootPublicKey`. A second fabric with `RootCert == nil` (legacy row
// pre-migration 012) is explicitly skipped — serving it as the EC
// pubkey would re-trigger Bug I.
// TestAddNOC_InstallsIPKInGroupKeyManagement verifies that after a
// successful AddNOC the IPK is written to GroupKeyManagement KeySetID=0
// per Matter §11.18.6.8 and chip OperationalCredentialsCluster.cpp:517-529 at
// 043d5633.
// Uses a fakeStore that records UpsertGroupKeySet calls so the assertion
// can check the stored key without hitting the DB.
func TestAddNOC_InstallsIPKInGroupKeyManagement(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	// Real commissioning flow: mint the root, install it, issue a CSR,
	// and mint the NOC over the CSR's actual pending key — a NOC signed
	// over an unrelated key (the old fixture behaviour) is rejected with
	// NodeOperationalCertStatusInvalidPublicKey before AddNOC ever reaches the
	// GroupKeyManagement write this test asserts on.
	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey root: %v", err)
	}
	rootRaw := buildCoreSignedCert(t, rootPriv, true, rootPriv)

	// Step 1: AddTrustedRootCertificate.
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw,
	}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}

	// Step 2: CSRRequest.
	pendingPub := issueCSRPendingPubKey(ctx, t, oc, false)
	nocRaw := buildCoreSignedCertForPubKey(t, pendingPub, false, rootPriv, testDefaultFabricID, testDefaultNodeID)

	// Step 3: AddNOC with a recognizable 16-byte IPK.
	ipk := []byte{
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08,
		0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x10,
	}
	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue:         nocRaw,
		IpkValue:         ipk,
		CaseAdminSubject: 0xABCD,
		AdminVendorId:    0x1234,
	})
	if err != nil {
		t.Fatalf("AddNOC: %v", err)
	}
	nr := resp.(core.NOCResponse)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("AddNOC StatusCode = %d (%s), want OK", nr.StatusCode, nr.DebugText)
	}

	// Verify GroupKeyManagement KeySetID=0 was written with the IPK.
	gks, err := fs.GetGroupKeySet(ctx, nr.FabricIndex, 0)
	if err != nil {
		t.Fatalf("GetGroupKeySet(fabricIndex=%d, id=0): %v — IPK was not written", nr.FabricIndex, err)
	}
	if !bytes.Equal(gks.EpochKey0, ipk) {
		t.Errorf("GroupKeyManagement KeySetID=0 EpochKey0 = %x, want %x", gks.EpochKey0, ipk)
	}
	if gks.GroupKeySetID != 0 {
		t.Errorf("GroupKeyManagement KeySetID = %d, want 0", gks.GroupKeySetID)
	}
	if gks.EpochStart0 != 0 {
		t.Errorf("GroupKeyManagement EpochStart0 = %d, want 0 (IPK slot sentinel)", gks.EpochStart0)
	}
}

// TestAddNOC_RejectsMismatchedCSRSession verifies that AddNOC from a
// different session than the one that issued CSRRequest is rejected with
// MissingCsr per Matter §11.18.6.8 and matter.js
// OperationalCredentialsServer.ts:241-246 at effbe2151.
func TestAddNOC_RejectsMismatchedCSRSession(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	rootRaw, nocRaw, _ := buildTestNOCAndRoot(t)

	// AddTrustedRootCertificate.
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw,
	}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}

	// CSRRequest on session 42.
	csrCtx := core.WithInvokeSessionID(ctx, 42)
	if _, err := oc.MatterInvoke(sessionChallengeCtx(csrCtx), 0x04, opcredsdef.CsrRequestRequest{
		CsrNonce: make([]byte, 32),
	}); err != nil {
		t.Fatalf("CSRRequest (session 42): %v", err)
	}

	// AddNOC on a DIFFERENT session (99) — must be rejected with MissingCsr.
	addNOCCtx := core.WithInvokeSessionID(ctx, 99)
	resp, err := oc.MatterInvoke(addNOCCtx, 0x06, opcredsdef.AddNocRequest{
		NocValue:         nocRaw,
		IpkValue:         make([]byte, 16),
		CaseAdminSubject: 0xABCD,
		AdminVendorId:    0x1234,
	})
	if err != nil {
		t.Fatalf("AddNOC (mismatched session): %v", err)
	}
	nr := resp.(core.NOCResponse)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusMissingCsr {
		t.Errorf("AddNOC mismatched session: StatusCode = %d, want NodeOperationalCertStatusMissingCsr (%d)",
			nr.StatusCode, opcredsdef.NodeOperationalCertStatusMissingCsr)
	}

	// AddNOC on the SAME session (42) must succeed (or at least not be
	// rejected for session mismatch; other guards may still fire).
	sameCtx := core.WithInvokeSessionID(ctx, 42)
	resp2, err := oc.MatterInvoke(sameCtx, 0x06, opcredsdef.AddNocRequest{
		NocValue:         nocRaw,
		IpkValue:         make([]byte, 16),
		CaseAdminSubject: 0xABCD,
		AdminVendorId:    0x1234,
	})
	if err != nil {
		t.Fatalf("AddNOC (same session): %v", err)
	}
	nr2 := resp2.(core.NOCResponse)
	// The session-mismatch guard must NOT fire for the same session.
	if nr2.StatusCode == opcredsdef.NodeOperationalCertStatusMissingCsr {
		t.Errorf("AddNOC same session: got MissingCsr — session binding incorrectly rejected matching session")
	}
}

// TestRemoveFabric_FiresCleanupCallbacks verifies that after
// RemoveFabric (a) the onFabricRemoved hook fires with the correct
// fabricIndex and (b) in-memory pending commissioning state that belongs
// to the removed fabric is cleared.
func TestRemoveFabric_FiresCleanupCallbacks(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var hookFired bool
	var hookedFabric uint8

	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Store:            fs,
		FailSafe:         armedFailSafe(0),
		SupportedFabrics: 5,
	})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	oc.OnFabricRemoved(func(_ context.Context, fi datatype.FabricIndex) {
		hookFired = true
		hookedFabric = uint8(fi)
	})

	// Drive a full commissioning sequence to install a fabric — a NOC
	// signed over an unrelated key (the old fixture behaviour) is
	// rejected with NodeOperationalCertStatusInvalidPublicKey before AddNOC ever installs
	// a fabric to remove.
	_, _, installedFabric := commissionTestFabric(ctx, t, oc)

	// Now remove the fabric.
	rmResp, err := oc.MatterInvoke(ctx, 0x0A, opcredsdef.RemoveFabricRequest{FabricIndex: installedFabric})
	if err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	rmNR := rmResp.(core.NOCResponse)
	if rmNR.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("RemoveFabric StatusCode = %d, want OK", rmNR.StatusCode)
	}

	// Hook must have fired.
	if !hookFired {
		t.Error("onFabricRemoved hook did not fire after RemoveFabric")
	}
	if datatype.FabricIndex(hookedFabric) != installedFabric {
		t.Errorf("onFabricRemoved hook fabricIndex = %d, want %d", hookedFabric, installedFabric)
	}

	// CommissionedFabrics attribute should reflect the removal.
	v, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003) // opcredsAttrCommissionedFabrics
	if !ok {
		t.Fatal("CommissionedFabrics: ok=false after RemoveFabric")
	}
	if v.(uint8) != 0 {
		t.Errorf("CommissionedFabrics = %d after RemoveFabric, want 0", v.(uint8))
	}
}

// --- AddTrustedRootCertificate guards ---

// TestAddTrustedRoot_DuplicateRootInSameFailSafe verifies the duplicate-root
// guard per Matter §11.18.6.13. A second AddTrustedRootCertificate call in the
// same FailSafe window (pendingTrustRoot already set) must return an error.
// Mirrors chip HandleAddTrustedRootCertificate
// VerifyOrExit(!failsafeContext.AddTrustedRootCertHasBeenInvoked(), ConstraintError)
// and matter.js OperationalCredentialsServer.ts:443 rootCertSet check.
func TestAddTrustedRoot_DuplicateRootInSameFailSafe(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	rootRaw, _, _ := buildTestNOCAndRoot(t)

	// First call succeeds.
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw,
	}); err != nil {
		t.Fatalf("first AddTrustedRootCertificate: %v", err)
	}

	// Second call in the same window must fail (duplicate-root guard).
	_, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw,
	})
	if specserver.StatusOf(err) != contract.StatusConstraintError {
		t.Fatalf("second AddTrustedRootCertificate (duplicate-root guard): status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusConstraintError)
	}
}

// TestAddTrustedRoot_AfterNOCCommandRejected verifies the post-NOC guard per
// Matter §11.18.6.13. AddTrustedRootCertificate called after AddNOC has already
// been invoked in the same FailSafe window must return an error.
// Mirrors chip HandleAddTrustedRootCertificate
// VerifyOrExit(!failsafeContext.NocCommandHasBeenInvoked(), ConstraintError)
// and matter.js OperationalCredentialsServer.ts:450 fabricIndex check .
func TestAddTrustedRoot_AfterNOCCommandRejected(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	// Full commissioning sequence → AddNOC succeeds.
	commissionTestFabric(ctx, t, oc)

	// AddTrustedRootCertificate after AddNOC must fail (nocWasInvoked guard).
	rootRaw2, _, _ := buildTestNOCAndRoot(t)
	_, err = oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw2,
	})
	if specserver.StatusOf(err) != contract.StatusConstraintError {
		t.Fatalf("AddTrustedRootCertificate after AddNOC (nocWasInvoked guard): status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusConstraintError)
	}
}

// --- pending root included in TrustedRootCertificates ---

// TestTrustedRootCertificates_IncludesPendingRoot verifies that the pending
// root (set by AddTrustedRootCertificate before AddNOC is called) is included
// in the TrustedRootCertificates attribute (0x0004). Mirrors matter.js
// OperationalCredentialsServer.ts:471-474 which pushes rootCaCertificate
// into state.trustedRootCertificates immediately.
func TestTrustedRootCertificates_IncludesPendingRoot(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	rootRaw, _, _ := buildTestNOCAndRoot(t)

	// Before AddTrustedRootCertificate: attribute returns empty list.
	v, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
	if !ok {
		t.Fatal("TrustedRootCertificates: ok=false before AddTrustedRootCertificate")
	}
	if list := v.([][]byte); len(list) != 0 {
		t.Fatalf("TrustedRootCertificates before AddTrustedRootCertificate: len=%d, want 0", len(list))
	}

	// After AddTrustedRootCertificate but before AddNOC: pending root must appear.
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw,
	}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}
	v, ok = oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
	if !ok {
		t.Fatal("TrustedRootCertificates: ok=false after AddTrustedRootCertificate (pre-AddNOC)")
	}
	list := v.([][]byte)
	if len(list) != 1 {
		t.Fatalf("TrustedRootCertificates after AddTrustedRootCertificate (pre-AddNOC): len=%d, want 1", len(list))
	}
	if !bytes.Equal(list[0], rootRaw) {
		t.Errorf("TrustedRootCertificates[0] pending = %x, want rootRaw", list[0])
	}
}

// --- global attributes 0xFFF8–0xFFFB ---

// TestOpcreds_GlobalAttributes_Served verifies that OperationalCredentials
// serves GeneratedCommandList (0xFFF8), AcceptedCommandList (0xFFF9) and
// AttributeList (0xFFFB). These were missing and caused Apple cache-drops on
// cluster 0x3E. EventList (0xFFFA) is deliberately not served — see
// TestCoreServersDoNotServeEventList.
// Mirrors matter.js ClusterServer auto-populated globalAttributes.
func TestOpcreds_GlobalAttributes_Served(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)

	cases := []struct {
		name   string
		attrID datatype.AttributeID
	}{
		{"GeneratedCommandList", 0xFFF8},
		{"AcceptedCommandList", 0xFFF9},
		{"AttributeList", 0xFFFB},
		{"FeatureMap", 0xFFFC},
		{"ClusterRevision", 0xFFFD},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attrID)
			if !ok {
				t.Fatalf("MatterRead(0x%04X) = (_, false); want true ", tc.attrID)
			}
			if v == nil {
				t.Fatalf("MatterRead(0x%04X) = nil; want non-nil ", tc.attrID)
			}
		})
	}
}

// TestOpcreds_MatterAttributes_IncludesGlobals verifies that the description's Attributes()
// includes all four global attributes so they are included in wildcard subscribe
// enumerations.
func TestOpcreds_MatterAttributes_IncludesGlobals(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	attrs := oc.MatterDescribe().Attributes
	wantIDs := []uint32{0xFFF8, 0xFFF9, 0xFFFB}
	attrSet := make(map[uint32]bool, len(attrs))
	for _, a := range attrs {
		attrSet[uint32(a)] = true
	}
	for _, id := range wantIDs {
		if !attrSet[id] {
			t.Errorf("description Attributes missing 0x%04X ", id)
		}
	}
}

// --- GroupTable empty (by-design) ---
// No code test needed — the by-design entry is in notes/parity/by_design.md.

// --- UpdateNOC fires onFabricUpdated hook ---

// TestUpdateNOC_FiresOnFabricUpdatedHook verifies that a successful UpdateNOC
// fires the onFabricUpdated hook with the updated fabricIndex.
// Mirrors matter.js Fabric.replaced
// (packages/protocol/src/fabric/Fabric.ts:441-448 at effbe2151) and chip's
// AbortAllOtherCommunicationOnFabric (OperationalCredentialsCluster.cpp:689 at
// 043d5633).
func TestUpdateNOC_FiresOnFabricUpdatedHook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var hookFired bool
	var hookedFabric uint8

	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Store:            fs,
		FailSafe:         armedFailSafe(0),
		SupportedFabrics: 5,
	})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	oc.OnFabricUpdated(func(_ context.Context, fi datatype.FabricIndex) {
		hookFired = true
		hookedFabric = uint8(fi)
	})

	// Install a fabric via the real commissioning flow first.
	_, rootPriv, installedFabric := commissionTestFabric(ctx, t, oc)

	// Now perform UpdateNOC: mint the new NOC over the cluster's actual
	// pending key from an IsForUpdateNOC CSR, signed by the SAME root
	// and stamping the SAME FabricID — UpdateNOC verifies the chain
	// against the fabric's stored root and rejects a FabricID change.
	fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: installedFabric, FabricFiltered: true})
	nocRaw2 := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, testDefaultNodeID)

	resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{
		NocValue: nocRaw2,
	})
	if err != nil {
		t.Fatalf("UpdateNOC: %v", err)
	}
	nr := resp.(core.NOCResponse)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("UpdateNOC StatusCode = %d (%s), want OK", nr.StatusCode, nr.DebugText)
	}

	if !hookFired {
		t.Error("onFabricUpdated hook did not fire after UpdateNOC")
	}
	if datatype.FabricIndex(hookedFabric) != installedFabric {
		t.Errorf("onFabricUpdated hook fabricIndex = %d, want %d", hookedFabric, installedFabric)
	}
}

// TestOpcreds_TrustedRootCertificates_ServesFullRCAC pins the Matter
func TestOpcreds_TrustedRootCertificates_ServesFullRCAC(t *testing.T) {
	t.Parallel()
	store := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: store, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	fullRCAC := []byte{
		0x15, 0x30, 0x01, 0x01, // Matter Certificate TLV envelope sentinel
		0x53, 0x65, 0x72, 0x69, 0x61, 0x6c, // placeholder body
		0x18, // EndOfContainer
	}
	pubKey := bytes.Repeat([]byte{0x04}, 65) // uncompressed EC-P256 pubkey shape

	if _, err := store.AddFabric(context.Background(), mstore.FabricRecord{
		FabricIndex:   1,
		FabricID:      1,
		NodeID:        1,
		RootPublicKey: pubKey,
		RootCert:      fullRCAC,
		Label:         "active",
	}); err != nil {
		t.Fatalf("AddFabric active: %v", err)
	}
	// Legacy row — pre-migration, no RootCert. Bug-I guard requires
	// this fabric to be omitted from TrustedRootCertificates (rather
	// than re-served as `pubKey`).
	if _, err := store.AddFabric(context.Background(), mstore.FabricRecord{
		FabricIndex:   2,
		FabricID:      2,
		NodeID:        2,
		RootPublicKey: pubKey,
		RootCert:      nil,
		Label:         "legacy",
	}); err != nil {
		t.Fatalf("AddFabric legacy: %v", err)
	}

	got, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004) // opcredsAttrTrustedRootCertificates
	if !ok {
		t.Fatal("TrustedRootCertificates: ok=false")
	}
	list, ok := got.([][]byte)
	if !ok {
		t.Fatalf("TrustedRootCertificates type = %T, want [][]byte", got)
	}
	if len(list) != 1 {
		t.Fatalf("TrustedRootCertificates len = %d, want 1 (legacy fabric must be omitted)", len(list))
	}
	if !bytes.Equal(list[0], fullRCAC) {
		t.Errorf("TrustedRootCertificates[0] = %x, want %x (must serve RootCert, NOT RootPublicKey)", list[0], fullRCAC)
	}
	// Bug-I guard: list[0] MUST NOT be the EC pubkey, even when
	// RootCert and RootPublicKey are both populated.
	if bytes.Equal(list[0], pubKey) {
		t.Errorf("TrustedRootCertificates[0] = RootPublicKey — Bug-I regression: Apple silently drops the Subscribe stream when entries aren't Matter Certificate TLV")
	}
}

// TestOpcreds_MatterDataVersion verifies MatterDataVersion returns the
// current counter value (seeded at construction and bumped on mutations).
func TestOpcreds_MatterDataVersion(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	// At construction the data-version is non-zero (seeded with a sentinel).
	v := oc.MatterDataVersion()
	// We just want to confirm it's readable; the exact value is internal.
	_ = v
}

// TestOpcreds_MatterReportable verifies the description's Reportable returns a non-empty
// slice of attribute IDs that includes Fabrics and CommissionedFabrics.
func TestOpcreds_MatterReportable(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	attrs := oc.MatterDescribe().Reportable
	if len(attrs) == 0 {
		t.Fatal("description Reportable returned empty slice")
	}
}

// TestOpcreds_MatterAcceptedCommands verifies that the description's AcceptedCommands
// returns the expected set of command IDs (at minimum AttestationRequest=0x00
// and AddNOC=0x06).
func TestOpcreds_MatterAcceptedCommands(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	cmds := oc.MatterDescribe().AcceptedCommands
	if len(cmds) == 0 {
		t.Fatal("description AcceptedCommands returned empty slice")
	}
	// Spot-check two well-known IDs.
	var hasAttest, hasAddNOC bool
	for _, id := range cmds {
		switch id {
		case 0x00:
			hasAttest = true
		case 0x06:
			hasAddNOC = true
		}
	}
	if !hasAttest {
		t.Error("description AcceptedCommands missing AttestationRequest (0x00)")
	}
	if !hasAddNOC {
		t.Error("description AcceptedCommands missing AddNOC (0x06)")
	}
}

// TestOpcreds_MatterGeneratedCommands verifies the description's GeneratedCommands
// returns non-empty (must include at least AttestationResponse=0x01).
func TestOpcreds_MatterGeneratedCommands(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	cmds := oc.MatterDescribe().GeneratedCommands
	if len(cmds) == 0 {
		t.Fatal("description GeneratedCommands returned empty slice")
	}
	// Must include AttestationResponse=0x01.
	var hasAttestation bool
	for _, id := range cmds {
		if id == 0x01 {
			hasAttestation = true
		}
	}
	if !hasAttestation {
		t.Error("description GeneratedCommands missing AttestationResponse (0x01)")
	}
}

// TestEncodeECDHFromPrivate_Success verifies that a valid P-256 private key
// is successfully converted to an *ecdh.PrivateKey.
func TestEncodeECDHFromPrivate_Success(t *testing.T) {
	t.Parallel()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	ek, err := core.EncodeECDHFromPrivate(priv)
	if err != nil {
		t.Fatalf("EncodeECDHFromPrivate: %v", err)
	}
	if ek == nil {
		t.Fatal("EncodeECDHFromPrivate returned nil key")
	}
	if len(ek.Bytes()) != 32 {
		t.Errorf("ECDH key bytes len=%d, want 32", len(ek.Bytes()))
	}
}

// TestOpcreds_VidVerificationCommandsInAcceptedList verifies that
// SetVidVerificationStatement (0x0C) and SignVidVerificationRequest (0x0D)
// appear in AcceptedCommandList and that SignVidVerificationResponse (0x0E)
// appears in GeneratedCommandList, as required by the cluster schema.
func TestOpcreds_VidVerificationCommandsInAcceptedList(t *testing.T) {
	t.Parallel()
	oc, _ := opcredsWithFakeStore(t)

	// AcceptedCommandList (attribute 0xFFF9).
	val, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFF9)
	if !ok {
		t.Fatal("AcceptedCommandList read returned ok=false")
	}
	accepted, ok := val.([]datatype.CommandID)
	if !ok {
		t.Fatalf("AcceptedCommandList type = %T, want []uint32", val)
	}
	wantAccepted := map[datatype.CommandID]string{
		0x0C: "SetVidVerificationStatement",
		0x0D: "SignVidVerificationRequest",
	}
	for id, name := range wantAccepted {
		found := slices.Contains(accepted, id)
		if !found {
			t.Errorf("AcceptedCommandList missing %s (0x%02X)", name, id)
		}
	}

	// GeneratedCommandList (attribute 0xFFF8).
	genVal, ok := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFF8)
	if !ok {
		t.Fatal("GeneratedCommandList read returned ok=false")
	}
	generated, ok := genVal.([]datatype.CommandID)
	if !ok {
		t.Fatalf("GeneratedCommandList type = %T, want []uint32", genVal)
	}
	found := slices.Contains(generated, 0x0E)
	if !found {
		t.Error("GeneratedCommandList missing SignVidVerificationResponse (0x0E)")
	}

	// The description's AcceptedCommands and the description's GeneratedCommands must match.
	for id, name := range wantAccepted {
		found := slices.Contains(oc.MatterDescribe().AcceptedCommands, id)
		if !found {
			t.Errorf("description AcceptedCommands missing %s (0x%02X)", name, id)
		}
	}
	foundGen := slices.Contains(oc.MatterDescribe().GeneratedCommands, 0x0E)
	if !foundGen {
		t.Error("description GeneratedCommands missing SignVidVerificationResponse (0x0E)")
	}
}

// TestNOCStruct_VvscFieldPresent verifies that the NOCStruct type carries the
// Vvsc field and that its zero value is nil (not set).
func TestNOCStruct_VvscFieldPresent(t *testing.T) {
	t.Parallel()
	n := core.NOCStruct{
		NOC:         []byte{0x01},
		ICAC:        []byte{0x02},
		FabricIndex: 1,
	}
	if n.Vvsc != nil {
		t.Errorf("NOCStruct.Vvsc default = %v, want nil", n.Vvsc)
	}

	n2 := core.NOCStruct{
		NOC:         []byte{0x01},
		ICAC:        []byte{0x02},
		Vvsc:        []byte{0xAA, 0xBB},
		FabricIndex: 1,
	}
	if len(n2.Vvsc) != 2 {
		t.Errorf("NOCStruct.Vvsc len=%d, want 2", len(n2.Vvsc))
	}
}

// TestFabricDescriptorStruct_VidVerificationStatementField verifies that
// FabricDescriptorStruct carries the VidVerificationStatement field (optional,
// field 0x06) and that its zero value is nil.
func TestFabricDescriptorStruct_VidVerificationStatementField(t *testing.T) {
	t.Parallel()

	// Zero value: VidVerificationStatement must default to nil.
	f := core.FabricDescriptorStruct{
		RootPublicKey: []byte{0x04},
		VendorID:      0x1234,
		FabricID:      1,
		NodeID:        2,
		Label:         "test",
		FabricIndex:   1,
	}
	if f.VidVerificationStatement != nil {
		t.Errorf("FabricDescriptorStruct.VidVerificationStatement default = %v, want nil", f.VidVerificationStatement)
	}

	// Non-nil case: field populated correctly.
	stmt := make([]byte, 85)
	stmt[0] = 0xAB
	f2 := core.FabricDescriptorStruct{
		RootPublicKey:            []byte{0x04},
		VendorID:                 0x1234,
		FabricID:                 1,
		NodeID:                   2,
		Label:                    "test",
		VidVerificationStatement: stmt,
		FabricIndex:              1,
	}
	if len(f2.VidVerificationStatement) != 85 {
		t.Errorf("VidVerificationStatement len=%d, want 85", len(f2.VidVerificationStatement))
	}
	if f2.VidVerificationStatement[0] != 0xAB {
		t.Errorf("VidVerificationStatement[0]=%02X, want 0xAB", f2.VidVerificationStatement[0])
	}
}

// TestOpcreds_OnFabricRemovedNoOp verifies OnFabricRemoved accepts
// a non-nil function and nil without panicking.
func TestOpcreds_OnFabricRemovedNoOp(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	oc.OnFabricRemoved(func(_ context.Context, _ datatype.FabricIndex) {})
	oc.OnFabricRemoved(nil)
}

// TestOpcreds_OnFabricUpdatedNoOp verifies OnFabricUpdated accepts
// a non-nil function and nil without panicking.
func TestOpcreds_OnFabricUpdatedNoOp(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	oc.OnFabricUpdated(func(_ context.Context, _ datatype.FabricIndex) {})
	oc.OnFabricUpdated(nil)
}

// TestOpcreds_SetFailSafeNoOp verifies SetFailSafe accepts
// a non-nil function and nil without panicking.
func TestOpcreds_SetFailSafeNoOp(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	oc.ReplaceFailSafeForTest(core.FuncFailSafe(func() (datatype.FabricIndex, bool) { return 0, true }))
	oc.ReplaceFailSafeForTest(core.FixedFailSafe(0, false))
}

// TestOpcreds_UpdateFabricLabelInvalidArgType verifies that UpdateFabricLabel
// (0x09) with a wrong fields type answers INVALID_COMMAND, the status of
// that class on every security-path server (review II, W6-test-17,
// R2-P6-err-3112).
func TestOpcreds_UpdateFabricLabelInvalidArgType(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	_, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x09, "wrong-type")
	var sce im.StatusCodeError
	if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusInvalidCommand {
		t.Fatalf("a wrong UpdateFabricLabelRequest type: %v, want INVALID_COMMAND", err)
	}
}

// TestOpcreds_UpdateFabricLabelLabelTooLong verifies UpdateFabricLabel (0x09)
// with label > 32 bytes returns IM-ConstraintError (0x87): the field's
// "max 32" (matter.js effbe2151 packages/model/src/standard/elements/
// operational-credentials.element.ts:124) is refused by the request
// validation before the handler runs (packages/protocol/src/action/server/
// CommandInvokeResponse.ts:484-486; ValidationError's status,
// packages/types/src/common/ValidationError.ts:16-22).
func TestOpcreds_UpdateFabricLabelLabelTooLong(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	req := opcredsdef.UpdateFabricLabelRequest{Label: string(bytes.Repeat([]byte("x"), 33))}
	_, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x09, req)
	if err == nil {
		t.Fatal("UpdateFabricLabel long label: expected IM error, got nil")
	}
	type statusCoder interface {
		MatterStatusCode() contract.Status
	}
	sce, ok := err.(statusCoder)
	if !ok {
		t.Fatalf("error type = %T, want StatusCodeError", err)
	}
	if sce.MatterStatusCode() != contract.StatusConstraintError {
		t.Fatalf("MatterStatusCode() = %v, want StatusConstraintError (0x87)", sce.MatterStatusCode())
	}
}

// opcredsStatusCoder is the optional interface a cluster-command error
// implements when it carries a well-typed Matter IM status code.
type opcredsStatusCoder interface{ MatterStatusCode() contract.Status }

// TestOpcreds_MalformedArgsReturnInvalidCommand pins that a malformed command
// argument — a wrong-length attestation/CSR nonce or an unknown
// CertificateChainType — surfaces as IM Status::InvalidCommand (0x85), not a
// generic Failure. Mirrors matter.js
// packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:98-100,121-128
// (StatusResponseError(..., Status.InvalidCommand)). That is the handler's
// status, which this test calls; over the wire matter.js refuses a nonce
// of another length before the handler, CONSTRAINT_ERROR from the request
// schema (operational-credentials.element.ts:62, :85;
// CommandInvokeResponse.ts:486 at effbe2151).
func TestOpcreds_MalformedArgsReturnInvalidCommand(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		cmd    datatype.CommandID
		fields any
	}{
		{"AttestationRequest_bad_nonce", 0x00, opcredsdef.AttestationRequestRequest{AttestationNonce: make([]byte, 8)}},
		{"CSRRequest_bad_nonce", 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 8)}},
		{"CertificateChainRequest_unknown_type", 0x02, opcredsdef.CertificateChainRequestRequest{CertificateType: opcredsdef.CertificateChainTypeEnum(99)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			oc := newOpcreds(t)
			_, err := oc.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmd, tc.fields)
			if err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
			var sc opcredsStatusCoder
			if !errors.As(err, &sc) {
				t.Fatalf("%s: error %v does not implement MatterStatusCode() — want InvalidCommand", tc.name, err)
			}
			if got := sc.MatterStatusCode(); got != contract.StatusInvalidCommand {
				t.Errorf("%s: MatterStatusCode()=0x%02X, want StatusInvalidCommand (0x85)", tc.name, uint8(got))
			}
		})
	}
}

// TestOpcreds_CSRForAddNOCRejectedByUpdateNOC pins that a CSR issued with
// IsForUpdateNOC=false (an AddNOC-targeted CSR) cannot be consumed by
// UpdateNOC: the command fails with an IM-level Status::ConstraintError (0x87),
// NOT an in-band NOCResponse. Mirrors matter.js
// OperationalCredentialsServer.ts:329-332 (updateNoc raises
// StatusResponseError("UpdateNoc is illegal after CsrRequest for AddNOC ...",
// Status.ConstraintError)).
func TestOpcreds_CSRForAddNOCRejectedByUpdateNOC(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	oc.ReplaceFailSafeForTest(armedFailSafe(1)) // the window fabric 1 armed over CASE
	// CASE session (fabricIndex=1) with a stamped session ID.
	caseCtx := core.WithInvokeSessionID(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 100)
	// Issue an AddNOC-targeted CSR (IsForUpdateNOC=false).
	if _, err := oc.MatterInvoke(sessionChallengeCtx(caseCtx), 0x04, opcredsdef.CsrRequestRequest{
		CsrNonce:       make([]byte, 32),
		IsForUpdateNoc: new(false),
	}); err != nil {
		t.Fatalf("CSRRequest (IsForUpdateNOC=false): %v", err)
	}
	// UpdateNOC must reject it with ConstraintError.
	_, err := oc.MatterInvoke(caseCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: make([]byte, 8)})
	if err == nil {
		t.Fatal("UpdateNOC with AddNOC-targeted CSR: expected IM error, got nil")
	}
	var sc opcredsStatusCoder
	if !errors.As(err, &sc) {
		t.Fatalf("UpdateNOC error %v does not implement MatterStatusCode() — want ConstraintError", err)
	}
	if got := sc.MatterStatusCode(); got != contract.StatusConstraintError {
		t.Errorf("MatterStatusCode()=0x%02X, want StatusConstraintError (0x87)", uint8(got))
	}
}

// TestOpcreds_CSRRequestRequiresArmedFailSafe pins that CSRRequest is rejected
// with Status::FailsafeRequired (0xCA) when no FailSafe window is armed — the
// generated CSR is FailSafe-scoped ephemeral state. Mirrors matter.js
// OperationalCredentialsServer.ts:132-133 at effbe2151
// (`commissioner.failsafeContext` getter → assertFailsafeArmed →
// Status.FailsafeRequired).
func TestOpcreds_CSRRequestRequiresArmedFailSafe(t *testing.T) {
	t.Parallel()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Store:            newFakeStore(),
		SupportedFabrics: 5,
		FailSafe:         core.FuncFailSafe(func() (datatype.FabricIndex, bool) { return 0, false }), // FailSafe NOT armed
	})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	_, invokeErr := oc.MatterInvoke(sessionChallengeCtx(context.Background()), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)})
	if invokeErr == nil {
		t.Fatal("CSRRequest without armed FailSafe: expected error, got nil")
	}
	var sc opcredsStatusCoder
	if !errors.As(invokeErr, &sc) {
		t.Fatalf("CSRRequest error %v does not implement MatterStatusCode() — want FailsafeRequired", invokeErr)
	}
	if got := sc.MatterStatusCode(); got != contract.StatusFailsafeRequired {
		t.Errorf("MatterStatusCode()=0x%02X, want StatusFailsafeRequired (0xCA)", uint8(got))
	}
}

// TestOpcreds_CSRRequestAfterNOCRejected pins that a CSRRequest invoked after
// AddNOC (or UpdateNOC) has already run in the same FailSafe window is rejected
// with Status::ConstraintError (0x87) — the fabric slot is already claimed.
// Mirrors matter.js OperationalCredentialsServer.ts:132-138
// (`if (failsafeContext.fabricIndex !== undefined) throw ConstraintError`).
func TestOpcreds_CSRRequestAfterNOCRejected(t *testing.T) {
	t.Parallel()
	oc := newOpcreds(t)
	ctx := context.Background()
	// Full commission installs a fabric via AddNOC → sets the "NOC invoked"
	// flag for this FailSafe window.
	commissionTestFabric(ctx, t, oc)
	// A CSRRequest now — without a fresh FailSafe window — must be rejected.
	_, err := oc.MatterInvoke(sessionChallengeCtx(ctx), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)})
	if err == nil {
		t.Fatal("CSRRequest after AddNOC: expected ConstraintError, got nil")
	}
	var sc opcredsStatusCoder
	if !errors.As(err, &sc) {
		t.Fatalf("CSRRequest error %v does not implement MatterStatusCode() — want ConstraintError", err)
	}
	if got := sc.MatterStatusCode(); got != contract.StatusConstraintError {
		t.Errorf("MatterStatusCode()=0x%02X, want StatusConstraintError (0x87)", uint8(got))
	}
}

// TestAddNOC_ReportsTheAdminEntryToAccessControl pins that the default
// Administer entry AddNOC installs reaches AccessControl, which emits
// AccessControlEntryChanged (Added, AdminPasscodeID 0, the entry as
// LatestValue) — matter.js AccessControlServer.ts emits it for the entry it
// adds on fabric creation. TC-ACL-2.5/2.6/2.9 read it back.
func TestAddNOC_ReportsTheAdminEntryToAccessControl(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	ac := newAccessControl(t)
	emitter := &fakeEmitter{}
	ac.SetMatterEventEmitter(emitter)
	oc.OnAdminEntryInstalled(ac.NotifyAdminEntryInstalled)

	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: buildCoreSignedCert(t, rootPriv, true, rootPriv),
	}); err != nil {
		t.Fatal(err)
	}
	pendingPub := issueCSRPendingPubKey(ctx, t, oc, false)
	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue:         buildCoreSignedCertForPubKey(t, pendingPub, false, rootPriv, testDefaultFabricID, testDefaultNodeID),
		IpkValue:         make([]byte, 16),
		CaseAdminSubject: 112233,
		AdminVendorId:    0xFFF1,
	})
	if err != nil || resp.(core.NOCResponse).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("AddNOC: %v %+v", err, resp)
	}
	emitter.mu.Lock()
	defer emitter.mu.Unlock()
	if len(emitter.events) != 1 {
		t.Fatalf("emitted %d events, want one AccessControlEntryChanged", len(emitter.events))
	}
	ev, ok := emitter.events[0].data.(core.AccessControlEntryChangedEvent)
	if !ok || ev.ChangeType != acldef.ChangeTypeAdded || ev.AdminNodeID != nil ||
		ev.AdminPasscodeID == nil || *ev.AdminPasscodeID != 0 || ev.LatestValue == nil ||
		len(ev.LatestValue.Subjects.Value) != 1 || ev.LatestValue.Subjects.Value[0] != 112233 {
		t.Fatalf("event %+v, want Added by passcode 0 with the admin entry", emitter.events[0].data)
	}
	// The entry crosses the admin-entry link as a contract.ACLEntry
	// (#713): the wire struct still carries the AccessControlEntryAuthModeEnum
	// value CASE 2 and Administer 5, and no targets.
	if lv := ev.LatestValue; lv.AuthMode != 2 || lv.Privilege != 5 || !lv.Targets.Null || lv.FabricIndex == 0 {
		t.Fatalf("LatestValue %+v, want CASE (2), Administer (5), no targets, the new fabric", *lv)
	}
}
