// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package endpoint_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// emptyACLLister lists nothing. What matters is that it is non-nil: a host
// that attaches an ACL source is asking for access control, and CheckACL
// fails closed without one for its own reasons.
type emptyACLLister struct{}

func (emptyACLLister) ListACL(context.Context, datatype.FabricIndex) ([]contract.ACLEntry, error) {
	return nil, nil
}

// TestUnresolvableFabricIsDenied is the guard on a silent authorisation
// bypass.
//
// CheckACL answers Success for fabric index 0 on a PASE session because that
// means "PASE, no fabric yet" — correct while commissioning. A session whose
// fabric the bridge cannot name at all carries another value, so that a host
// with an ACL and a session lookup that does not resolve never has a CASE
// session pass without the access check.
//
// The two are distinct values: 0 is "legitimately no fabric",
// FabricIndexUnresolvable is "the bridge does not know". An unknown fabric
// cannot be checked against anything, so it is denied.
func TestUnresolvableFabricIsDenied(t *testing.T) {
	t.Parallel()

	// A dispatcher over a real topology: NewTopologyDispatcher(nil) is nil,
	// SetACLLister on it does nothing, and CheckACL then denies every
	// non-PASE call whatever the fabric. The ACL source grants every
	// fabric, so the denial below comes from the guard on the unresolvable
	// index and nothing else: an empty ACL would deny it on its own.
	d := endpoint.NewTopologyDispatcher(&endpoint.Topology{Version: versiontest.Profile()})
	d.SetACLLister(endpoint.UnenforcedACL{})
	// Positive control: the same call on a real fabric is granted.
	if got := d.CheckACL(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 1}, 1, 0x0006, 1); got != contract.StatusSuccess {
		t.Fatalf("CheckACL(fabric 1) = %v, want Success — the control does not reach the ACL source", got)
	}

	got := d.CheckACL(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: endpoint.FabricIndexUnresolvable, NodeID: 1}, 1, 0x0006, 1)
	if got.IsSuccess() {
		t.Fatal("an unresolvable fabric was granted access — it is indistinguishable from a CASE " +
			"session whose fabric the bridge could not name, which is the bypass this guards")
	}
	if got != contract.StatusUnsupportedAccess {
		t.Errorf("CheckACL(unresolvable) = %v, want UnsupportedAccess", got)
	}
}

// TestPASEStillPassesTheAccessCheck is the negative control, and the reason
// the unresolvable fabric is a second value rather than "deny index 0": commissioning
// genuinely has no fabric, and denying it would stop a device being paired at
// all.
func TestPASEStillPassesTheAccessCheck(t *testing.T) {
	t.Parallel()

	d := endpoint.NewTopologyDispatcher(nil)
	d.SetACLLister(emptyACLLister{})

	pase := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	if got := d.CheckACL(pase, contract.Subject{AuthMode: datatype.AuthModePASE, NodeID: 1}, 1, 0x0006, 1); !got.IsSuccess() {
		t.Fatalf("a PASE session (fabric 0) was denied: %v — commissioning has no fabric to check "+
			"against", got)
	}
	// Without a dispatcher ACL source as well: commissioning needs none.
	if got := endpoint.NewTopologyDispatcher(nil).CheckACL(pase, contract.Subject{AuthMode: datatype.AuthModePASE}, 1, 0x0006, 1); !got.IsSuccess() {
		t.Fatalf("a PASE session was denied without an ACL source: %v", got)
	}
}

// TestFabricZeroWithoutPASEIsDenied: the implicit Administer is the PASE
// auth mode's, never a missing fabric's — matter.js
// packages/protocol/src/interaction/FabricAccessControl.ts:189-191 grants it
// on `authMode === Pase && isCommissioning` only. A CASE session whose
// fabric could not be resolved to a real one is denied.
func TestFabricZeroWithoutPASEIsDenied(t *testing.T) {
	t.Parallel()

	// A dispatcher over a real topology, so the ACL source below is the
	// one CheckACL consults: on NewTopologyDispatcher(nil) every non-PASE
	// call is denied for want of a dispatcher, and the fabric-0 guard this
	// test is named for held nothing.
	d := endpoint.NewTopologyDispatcher(&endpoint.Topology{Version: versiontest.Profile()})
	d.SetACLLister(emptyACLLister{})
	if got := d.CheckACL(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, NodeID: 1}, 1, 0x0006, 1); got != contract.StatusUnsupportedAccess {
		t.Fatalf("CheckACL(fabric 0, not PASE) = %v, want UnsupportedAccess", got)
	}
	// An all-granting ACL grants on a fabric, never on a missing or an
	// unnamed one.
	d.SetACLLister(endpoint.UnenforcedACL{})
	// Positive control on the same dispatcher: a real fabric is granted,
	// so the denials below come from the fabric guard and nothing else.
	if got := d.CheckACL(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 1}, 1, 0x0006, 1); got != contract.StatusSuccess {
		t.Fatalf("UnenforcedACL CheckACL(fabric 1) = %v, want Success — the control does not reach the ACL", got)
	}
	for _, fabric := range []uint8{0, uint8(endpoint.FabricIndexUnresolvable)} {
		if got := d.CheckACL(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(fabric), NodeID: 1}, 1, 0x0006, 1); got != contract.StatusUnsupportedAccess {
			t.Errorf("UnenforcedACL CheckACL(fabric %d, not PASE) = %v, want UnsupportedAccess", fabric, got)
		}
	}
}

// TestUnresolvableIsOutsideTheValidFabricRange pins the choice of value
// against the specification rather than against convenience. Matter
// constrains a fabric index to "1 to 254" (matter.js
// packages/model/src/standard/elements/operational-credentials.element.ts:129,
// and the global FabricIndex field, fabric-index.element.ts:12-15), so 255
// cannot collide with a real fabric.
// If that ever changes, this fails here rather than by granting access to
// whatever fabric 255 became.
func TestUnresolvableIsOutsideTheValidFabricRange(t *testing.T) {
	t.Parallel()

	if endpoint.FabricIndexUnresolvable >= 1 && endpoint.FabricIndexUnresolvable <= 254 {
		t.Fatalf("FabricIndexUnresolvable = %d, inside Matter's valid range of 1 to 254 — it would "+
			"collide with a real fabric", endpoint.FabricIndexUnresolvable)
	}
	if endpoint.FabricIndexUnresolvable == 0 {
		t.Fatal("FabricIndexUnresolvable is 0, which already means \"PASE, no fabric yet\" — the " +
			"whole point is that the two are distinguishable")
	}
}
