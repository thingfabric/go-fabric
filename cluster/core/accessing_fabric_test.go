// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// The command sides of cluster/core read the accessing fabric through
// contract.Subject.AccessingFabric: a subject that is not a peer accesses
// from no fabric, whatever its Fabric field says, and is never a PASE
// session. Each test sends a command with such subjects and expects the
// refusal a subject without a fabric gets; the same command from a peer
// is accepted, so no fixture passes by refusing everything.

// nonPeers are subjects that are not peers: the node itself and an
// unauthenticated subject, each without a fabric and naming fabric 1.
func nonPeers() map[string]contract.Subject {
	return map[string]contract.Subject{
		"the node itself":                   contract.InternalSubject(),
		"the node itself naming fabric 1":   {AuthMode: datatype.AuthModeInternal, Fabric: 1},
		"no authentication":                 {},
		"no authentication naming fabric 1": {AuthMode: datatype.AuthModeNone, Fabric: 1},
	}
}

// TestFailSafeArmedForCountsFabricZeroOnlyForPASE: group C's one rule. A
// fail-safe armed over PASE (fabric 0) is armed for a PASE subject only —
// not for the node itself, a subject nobody stated, or a hand-built CASE
// subject without a fabric. One armed for fabric 1 is armed for a peer of
// fabric 1, the PASE session AddNOC adopted included, and for no
// non-peer naming fabric 1.
func TestFailSafeArmedForCountsFabricZeroOnlyForPASE(t *testing.T) {
	t.Parallel()
	overPASEArm := func() (datatype.FabricIndex, bool) { return 0, true }
	fabric1Arm := func() (datatype.FabricIndex, bool) { return 1, true }
	if !core.FailSafeArmedFor(overPASEArm, contract.Subject{AuthMode: datatype.AuthModePASE}) {
		t.Error("a PASE subject is not armed-for a fail-safe armed over PASE")
	}
	if core.FailSafeArmedFor(overPASEArm, contract.Subject{AuthMode: datatype.AuthModeCASE}) {
		t.Error("a CASE subject without a fabric is armed-for a fail-safe armed over PASE")
	}
	for name, s := range nonPeers() {
		if core.FailSafeArmedFor(overPASEArm, s) || core.FailSafeArmedFor(fabric1Arm, s) {
			t.Errorf("%s is armed-for a fail-safe", name)
		}
	}
	if !core.FailSafeArmedFor(fabric1Arm, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7}) {
		t.Error("a CASE peer of fabric 1 is not armed-for its fabric's fail-safe")
	}
	if !core.FailSafeArmedFor(fabric1Arm, contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 1}) {
		t.Error("the PASE session AddNOC adopted onto fabric 1 is not armed-for its fabric's fail-safe")
	}
	if core.FailSafeArmedFor(nil, contract.Subject{AuthMode: datatype.AuthModePASE}) {
		t.Error("a nil fail-safe port reads armed")
	}
}

// TestArmFailSafeRefusesASubjectThatIsNoPeer: general_commissioning.go
// handleArmFailSafe. A subject that is not a peer neither arms nor
// disarms; a PASE subject arms.
func TestArmFailSafeRefusesASubjectThatIsNoPeer(t *testing.T) {
	t.Parallel()
	gc := defaultGencomm(t)
	for name, s := range nonPeers() {
		for _, expiry := range []uint16{60, 0} {
			_, err := gc.MatterInvoke(contract.WithSubject(context.Background(), s), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: expiry})
			if got := specserver.StatusOf(err); got != contract.StatusUnsupportedAccess {
				t.Errorf("ArmFailSafe(%d) by %s = %v (%v), want UnsupportedAccess", expiry, name, got, err)
			}
		}
	}
	if gc.FailSafeArmed() {
		t.Fatal("a subject that is no peer armed the fail-safe")
	}
	resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
	if err != nil || resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ArmFailSafe over PASE = %#v, %v; want OK", resp, err)
	}
	if !gc.FailSafeArmed() {
		t.Fatal("the PASE arm did not arm")
	}
}

// TestOpcredsFailSafeCommandsOfASubjectThatIsNoPeer: operational_credentials.go
// failSafeRequired and CSRRequest. On a fail-safe armed over PASE, a
// subject that is not a peer is FAILSAFE_REQUIRED — its CSRRequest for an
// UpdateNOC too, which does not read as one over PASE — while the PASE
// subject's CSRRequest is served and its UpdateNOC CSR is INVALID_COMMAND.
func TestOpcredsFailSafeCommandsOfASubjectThatIsNoPeer(t *testing.T) {
	t.Parallel()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), SupportedFabrics: 5, FailSafe: core.FixedFailSafe(0, true)})
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range nonPeers() {
		ctx := core.WithInvokeAttestationChallenge(contract.WithSubject(context.Background(), s), make([]byte, 16))
		for _, forUpdate := range []bool{false, true} {
			_, err := oc.MatterInvoke(ctx, 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32), IsForUpdateNoc: new(forUpdate)})
			if got := specserver.StatusOf(err); got != contract.StatusFailsafeRequired {
				t.Errorf("CSRRequest(IsForUpdateNOC=%v) by %s = %v (%v), want FailsafeRequired", forUpdate, name, got, err)
			}
		}
		_, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: []byte{0x15}})
		if got := specserver.StatusOf(err); got != contract.StatusFailsafeRequired {
			t.Errorf("AddTrustedRootCertificate by %s = %v (%v), want FailsafeRequired", name, got, err)
		}
	}
	pase := core.WithInvokeAttestationChallenge(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), make([]byte, 16))
	if _, err := oc.MatterInvoke(pase, 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32), IsForUpdateNoc: new(true)}); specserver.StatusOf(err) != contract.StatusInvalidCommand {
		t.Errorf("CSRRequest(IsForUpdateNOC) over PASE = %v, want InvalidCommand", err)
	}
	if _, err := oc.MatterInvoke(pase, 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}); err != nil {
		t.Errorf("CSRRequest over PASE = %v, want served", err)
	}
}

// TestFabricScopedCommandsOfASubjectThatIsNoPeer: group A (groups.go
// MatterInvoke) and group D (general_commissioning.go
// CommissioningComplete). A subject that is not a peer accesses from no
// fabric: Groups answers UnsupportedAccess, CommissioningComplete
// InvalidAuthentication — also when it names fabric 1.
func TestFabricScopedCommandsOfASubjectThatIsNoPeer(t *testing.T) {
	t.Parallel()
	f := newGroupsFixture(t, 0)
	gc := defaultGencomm(t)
	for name, s := range nonPeers() {
		ctx := contract.WithSubject(context.Background(), s)
		if _, err := f.ep3.MatterInvoke(ctx, 0x00, groupsdef.AddGroupRequest{GroupId: 1}); statusOf(err) != contract.StatusUnsupportedAccess {
			t.Errorf("AddGroup by %s = %v, want UnsupportedAccess", name, err)
		}
		resp, err := gc.MatterInvoke(ctx, 0x04, nil)
		if r, ok := resp.(gencommdef.CommissioningCompleteResponse); err != nil || !ok || r.ErrorCode != gencommdef.CommissioningErrorInvalidAuthentication {
			t.Errorf("CommissioningComplete by %s = %#v, %v; want InvalidAuthentication", name, resp, err)
		}
	}
	if status := f.addGroup(t, f.ep3, 1, ""); status != contract.StatusSuccess {
		t.Fatalf("AddGroup by a CASE peer of fabric 1 = %v, want Success", status)
	}
}
