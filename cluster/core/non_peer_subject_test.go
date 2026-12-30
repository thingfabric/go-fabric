// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec/messages"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The write and command sides read the accessing fabric through
// contract.Subject.FabricView: a subject built by hand that is neither a
// peer nor the node itself carries no fabric, whatever its Fabric field
// says. Each test writes or invokes with such a subject, naming fabric 1,
// and expects the refusal a session without a fabric gets; the same call
// as a CASE peer of fabric 1 is accepted, so the fixture cannot pass by
// refusing everything.

// handBuilt is a subject with no authentication that names fabric 1.
func handBuilt() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeNone, Fabric: 1, FabricFiltered: true})
}

// casePeer is a CASE peer of fabric 1.
func casePeer() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0xCAFE, FabricFiltered: true})
}

// TestBindingWriteHandBuiltSubjectHasNoFabric: binding.go writeChanged.
func TestBindingWriteHandBuiltSubjectHasNoFabric(t *testing.T) {
	t.Parallel()
	entries := []bindingdef.TargetStruct{{Node: new(datatype.NodeID(1)), Endpoint: new(datatype.EndpointNumber(2)), Cluster: new(datatype.ClusterID(0x0006)), FabricIndex: 1}}
	if _, err := sourcedBinding().MatterWrite(handBuilt(), 0x0000, entries); statusOf(err) != contract.StatusUnsupportedAccess {
		t.Fatalf("Binding write by a hand-built subject = %v, want UnsupportedAccess", err)
	}
	if _, err := sourcedBinding().MatterWrite(casePeer(), 0x0000, entries); err != nil {
		t.Fatalf("Binding write by a CASE peer of fabric 1 = %v, want accepted", err)
	}
}

// TestAccessControlWriteHandBuiltSubjectHasNoFabric: access_control.go
// writeFabric.
func TestAccessControlWriteHandBuiltSubjectHasNoFabric(t *testing.T) {
	t.Parallel()
	st := &recordingACLStore{}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	ext := []acldef.AccessControlExtensionStruct{{Data: encodeExtensionTLV(t), FabricIndex: 1}}
	if _, err := ac.MatterWrite(handBuilt(), 0x0001, ext); statusOf(err) != contract.StatusUnsupportedAccess {
		t.Fatalf("Extension write by a hand-built subject = %v, want UnsupportedAccess", err)
	}
	if _, err := ac.MatterWrite(casePeer(), 0x0001, ext); err != nil {
		t.Fatalf("Extension write by a CASE peer of fabric 1 = %v, want accepted", err)
	}
}

// TestMessagesInvokeHandBuiltSubjectHasNoFabric: messages.go
// MatterInvoke.
func TestMessagesInvokeHandBuiltSubjectHasNoFabric(t *testing.T) {
	t.Parallel()
	m, _, _ := newMessages(t, 0)
	err := decodeAndInvoke(t, m, handBuilt(), messages.CmdPresentMessagesRequest, presentRequest(messageID(1), "one"))
	if statusOf(err) != contract.StatusUnsupportedAccess {
		t.Fatalf("PresentMessagesRequest by a hand-built subject = %v, want UnsupportedAccess", err)
	}
	if err := decodeAndInvoke(t, m, casePeer(), messages.CmdPresentMessagesRequest, presentRequest(messageID(1), "one")); err != nil {
		t.Fatalf("PresentMessagesRequest by a CASE peer of fabric 1 = %v, want accepted", err)
	}
}
