// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// aclReadingEmitterP8G is an event emitter whose hook reads the Acl list
// on the emitter's goroutine, as a synchronous host observer may
// (node.Observers.OnEvent runs on the emitter's goroutine).
type aclReadingEmitterP8G struct {
	a     *AccessControl
	ctx   context.Context
	reads atomic.Int32
}

func (e *aclReadingEmitterP8G) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, _ any, _ contract.EventPriority) {
	if _, ok := e.a.MatterRead(e.ctx, accessControlAttrACL); ok {
		e.reads.Add(1)
	}
}

// TestAccessControlEventHookReadsAclDuringAWriteP8G (decision 681, gate
// a-B1 of R5-conc-5004): an Acl write emits AccessControlEntryChanged
// while it holds writeMu; a hook that reads Acl from inside that emit
// returns, and the write with it. Before, the read took writeMu on the
// goroutine that held it and the write never returned. Not parallel:
// WaitParkedOnMutexA1 reads every goroutine's stack.
func TestAccessControlEventHookReadsAclDuringAWriteP8G(t *testing.T) {
	ctx := context.Background()
	const f datatype.FabricIndex = 3
	st := &dropACLStore{acl: map[uint8][]store.ACLEntry{uint8(f): {dropAdmin(uint8(f))}}, fabrics: []datatype.FabricIndex{f}}
	a, err := NewAccessControl(ctx, AccessControlConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	wctx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: f, FabricFiltered: true})
	em := &aclReadingEmitterP8G{a: a, ctx: wctx}
	a.SetEndpoint(0)
	a.SetMatterEventEmitter(em)

	rows := []acldef.AccessControlEntryStruct{
		{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{0x1003}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: f},
		{Privilege: 3, AuthMode: 2, Subjects: spec.ValueOf([]uint64{0x2003}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: f},
	}
	var werr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, werr = a.MatterWrite(wctx, accessControlAttrACL, rows)
	}()
	if WaitParkedOnMutexA1(t, done, "listACLMarking") {
		t.Fatal("the hook's Acl read waits for writeMu, which the emitting write holds: the write never returns")
	}
	<-done
	if werr != nil {
		t.Fatal(werr)
	}
	if n := em.reads.Load(); n == 0 {
		t.Error("the hook read nothing: the write emitted no event")
	}
}

// TestAccessControlDropForgetsTheOwedContextP8G (R4-err-4055, gate a N1):
// a fabric's drop forgets the context its failed auxiliary change left
// owed, so an event of a later fabric at the same index never names the
// dropped fabric's administrator.
func TestAccessControlDropForgetsTheOwedContextP8G(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const f datatype.FabricIndex = 3
	st := &dropACLStore{acl: map[uint8][]store.ACLEntry{uint8(f): {dropAdmin(uint8(f))}}, fabrics: []datatype.FabricIndex{f}}
	a, err := NewAccessControl(ctx, AccessControlConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.auxOwedCtx = map[datatype.FabricIndex]context.Context{f: contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: f, FabricFiltered: true}), 1: ctx}
	a.mu.Unlock()
	st.removeFabric(uint8(f))
	if err := a.MatterDropFabric(ctx, f); err != nil {
		t.Fatal(err)
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if _, ok := a.auxOwedCtx[f]; ok {
		t.Error("the drop kept the dropped fabric's owed context")
	}
	if _, ok := a.auxOwedCtx[1]; !ok {
		t.Error("the drop of fabric 3 forgot fabric 1's owed context")
	}
}
