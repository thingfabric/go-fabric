// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
)

// TestWildcardInvokeTargetGates pins the access and fabric-scope checks of
// a wildcard-endpoint invoke's expansion (invokeGate.wildcardTarget, the
// gate of matter.js #wildcardTargetOf,
// packages/protocol/src/action/server/CommandInvokeResponse.ts:373-404 at
// 2fc8945be, the fabric check :394). Each case runs or skips a command on
// endpoints 2 and 3 of a dispatcher that grants every ACL check it is
// asked, so only the gate decides:
//
//   - over PASE (no accessing fabric) a command that is not fabric-scoped
//     runs, and the ACL is never consulted — the subject ACL is a CASE
//     check, PASE holds the implicit Administer ([invokeGate] `pase`);
//   - over PASE a fabric-scoped command runs nowhere (no accessing
//     fabric);
//   - over CASE on fabric 1 a fabric-scoped command runs, after the ACL.
//
// What each case catches: without wildcardTarget's `!g.pase` the first
// runs nowhere (the access check refuses a subject without a fabric); with the fabric check's `&&` turned to
// `||` the first and the third fail.
func TestWildcardInvokeTargetGates(t *testing.T) {
	t.Parallel()
	const (
		onOff, toggle      uint32 = 0x0006, 0x02
		groups, addGroup   uint32 = 0x0004, 0x00
		caseSubject        uint64 = 0x77
		fabric, noFabric   uint8  = 1, 0
		wantRun, wantNoRun        = true, false
	)
	if versiontest.Profile().IsFabricScopedInvoke(datatype.ClusterID(onOff), datatype.CommandID(toggle)) || !versiontest.Profile().IsFabricScopedInvoke(datatype.ClusterID(groups), datatype.CommandID(addGroup)) {
		t.Fatal("precondition: OnOff.Toggle is not fabric-scoped and Groups.AddGroup is")
	}
	pase := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: datatype.FabricIndex(noFabric)})
	caseSession := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(fabric), NodeID: datatype.NodeID(caseSubject)})
	for _, c := range []struct {
		name       string
		ctx        context.Context
		cmd        CommandInvocation
		run        bool
		aclChecked bool
	}{
		{"PASE, not fabric-scoped", pase, wildcardInvoke(datatype.ClusterID(onOff), datatype.CommandID(toggle)), wantRun, false},
		{"PASE, fabric-scoped", pase, wildcardInvoke(datatype.ClusterID(groups), datatype.CommandID(addGroup)), wantNoRun, false},
		{"CASE, fabric-scoped", caseSession, wildcardInvoke(datatype.ClusterID(groups), datatype.CommandID(addGroup)), wantRun, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := &plainWildcardDispatcher{}
			ctx := contract.WithSubject(c.ctx, func() contract.Subject { s := contract.SubjectOf(c.ctx); s.Timed = false; return s }())
			HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), InvokeRequest{Invokes: []CommandInvocation{c.cmd}})
			eps := make([]uint16, 0, len(d.ran()))
			for _, p := range d.ran() {
				eps = append(eps, uint16(p.Endpoint))
			}
			want := []uint16(nil)
			if c.run {
				want = []uint16{2, 3}
			}
			if !slices.Equal(eps, want) {
				t.Errorf("ran on %v, want %v", eps, want)
			}
			if got := len(d.checked) > 0; got != c.aclChecked {
				t.Errorf("ACL consulted = %v (fabrics %v), want %v", got, d.checked, c.aclChecked)
			}
		})
	}
}

// TestGroupWriteNeedsGroupSubject pins HandleGroupWrite's guard: a
// write whose subject is no group's is answered SUCCESS without judging or
// writing anything — there is no group to map the path to and no gate to
// hold. The unsuppressed and timed checks before it still apply (controls
// in group_parity_matterjs_test.go). Mutation: the guard turned off judges
// the concrete path (InvalidAction). A dispatcher that cannot authorize a
// write per endpoint is no [GroupDispatcher]; handing it to the handler does
// not compile (TestGroupHandlersNeedAGroupDispatcher).
func TestGroupWriteNeedsGroupSubject(t *testing.T) {
	t.Parallel()
	group := ConcreteAttributePath{Cluster: 6, Attribute: 0x4001, HasCluster: true, HasAttribute: true}
	concrete := group
	concrete.Endpoint, concrete.HasEndpoint = 2, true
	write := func(p ConcreteAttributePath) WriteRequest {
		return WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{{Path: p, Value: AttributeValue{Value: uint16(5)}}}}
	}
	t.Run("no group subject", func(t *testing.T) {
		t.Parallel()
		d := &groupFakeDispatcher{}
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 7})
		if got := HandleGroupWrite(ctx, d, contract.SubjectOf(ctx), write(concrete)).Status; got != contract.StatusSuccess {
			t.Errorf("status %v, want SUCCESS", got)
		}
		if len(d.written) != 0 || len(d.acl) != 0 {
			t.Errorf("wrote %v, checked %v; want nothing", d.written, d.acl)
		}
	})
}

// TestGroupHandlersNeedAGroupDispatcher pins that a group message to a
// dispatcher that cannot run one is a compile error: every group handler
// takes a [GroupDispatcher], and a plain [Dispatcher] is not one.
func TestGroupHandlersNeedAGroupDispatcher(t *testing.T) {
	t.Parallel()
	group := reflect.TypeFor[GroupDispatcher]()
	if reflect.TypeFor[Dispatcher]().Implements(group) {
		t.Fatal("a plain Dispatcher implements GroupDispatcher")
	}
	for name, handler := range map[string]any{
		"HandleGroupInvoke": HandleGroupInvoke,
		"HandleGroupWrite":  HandleGroupWrite,
	} {
		if got := reflect.TypeOf(handler).In(1); got != group {
			t.Errorf("%s takes a %v, want an im.GroupDispatcher", name, got)
		}
	}
}
