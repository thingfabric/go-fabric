// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// notifyingCounterServer is counterServer that also reports its own
// change, as a server keeping its own attribute state does: through
// OnAttributeChange (origin OriginCommand inside its command).
type notifyingCounterServer struct {
	counterServer
	mu  sync.Mutex
	cbs []func(context.Context, contract.Change)
}

func (s *notifyingCounterServer) OnAttributeChange(cb func(context.Context, contract.Change)) (unsubscribe func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cbs = append(s.cbs, cb)
	return func() {}
}

func (s *notifyingCounterServer) fire(origin contract.Origin) {
	s.mu.Lock()
	cbs := append([]func(context.Context, contract.Change){}, s.cbs...)
	s.mu.Unlock()
	for _, cb := range cbs {
		cb(context.Background(), contract.Change{Attributes: []datatype.AttributeID{0}, Origin: origin})
	}
}

func (s *notifyingCounterServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	s.n.Add(1)
	s.fire(contract.OriginCommand)
	return nil, nil
}

// valueNotifyingCounterServer reports its change through
// [contract.ChangeNotifier].
type valueNotifyingCounterServer struct {
	counterServer
	mu  sync.Mutex
	cbs []func(context.Context)
}

func (s *valueNotifyingCounterServer) OnMatterValueChanged(cb func(context.Context)) (unsubscribe func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cbs = append(s.cbs, cb)
	return func() {}
}

func (s *valueNotifyingCounterServer) fire() {
	s.mu.Lock()
	cbs := append([]func(context.Context){}, s.cbs...)
	s.mu.Unlock()
	for _, cb := range cbs {
		cb(context.Background())
	}
}

func (s *valueNotifyingCounterServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	s.n.Add(1)
	s.fire()
	return nil, nil
}

// TestCommandAdvancesTheDataVersionOnce: a command is one commit and advances its cluster's DataVersion
// once, whether the server reports its own change during the command, reports it as a value change, or
// reports nothing and the before/after comparison finds it (matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1662-1673 at 2fc8945be: a commit notes each
// changed property, then advances the version once). A change the server reports outside a command still
// advances the version by itself, once.
func TestCommandAdvancesTheDataVersionOnce(t *testing.T) {
	t.Parallel()
	type server struct {
		name    string
		srv     contract.ClusterServer
		n       func() uint32
		outside func() // a change the server reports outside a command; nil: none
	}
	compared := &counterServer{}
	attribute := &notifyingCounterServer{}
	value := &valueNotifyingCounterServer{}
	for _, tc := range []server{
		{"compared", compared, compared.n.Load, nil},
		{"attribute change", attribute, attribute.n.Load, func() { attribute.n.Add(1); attribute.fire(contract.OriginHostSet) }},
		{"value change", value, value.n.Load, func() { value.n.Add(1); value.fire() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				h := newSecureHarnessWith(t, func(*store.Store, datatype.FabricIndex) (Snapshotter, []contract.ClusterServer) {
					return nil, []contract.ClusterServer{tc.srv}
				})
				h.allowAll()
				attachSpied(h.bridge, newSpiedManager(subscription.Config{Version: versiontest.Profile()}, (&reachAttrReporterSpy{}).report, nil))
				root := h.bridge.Topology().FindByID(0)
				cluster := tc.srv.MatterDescribe().ID
				before := root.ClusterDataVersion(cluster)
				h.invoke(0, cluster, 0, nil)
				if tc.n() != 1 {
					t.Fatalf("the command ran %d times, want 1", tc.n())
				}
				if after := root.ClusterDataVersion(cluster); after-before != 1 {
					t.Fatalf("the command advanced the DataVersion by %d (%d → %d), want 1", after-before, before, after)
				}
				if tc.outside == nil {
					return
				}
				before = root.ClusterDataVersion(cluster)
				tc.outside()
				if after := root.ClusterDataVersion(cluster); after-before != 1 {
					t.Fatalf("a change outside a command advanced the DataVersion by %d, want 1", after-before)
				}
			})
		})
	}
}

// brokenAfterCommandServer reports its own change inside its command, then
// panics, and leaves itself in a state in which its next read panics once
// too.
type brokenAfterCommandServer struct {
	notifyingCounterServer
	readPanics atomic.Bool
}

func (s *brokenAfterCommandServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if s.readPanics.Swap(false) {
		panic("read after the failed command")
	}
	return s.notifyingCounterServer.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
}

func (s *brokenAfterCommandServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	s.n.Add(1)
	s.fire(contract.OriginCommand)
	s.readPanics.Store(true)
	panic("command")
}

// TestCommandWhoseReadPanicsEndsItsCommit: a command panics and so does
// the read after it that the comparison makes. The commit the command
// opened still ends — what the server reported while it ran is reported
// with one DataVersion advance — and the server's later reports advance
// the version again, one each. A commit left open would hold every later
// report of the cluster.
func TestCommandWhoseReadPanicsEndsItsCommit(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := &brokenAfterCommandServer{}
		h := newSecureHarnessWith(t, func(*store.Store, datatype.FabricIndex) (Snapshotter, []contract.ClusterServer) {
			return nil, []contract.ClusterServer{srv}
		})
		h.allowAll()
		attachSpied(h.bridge, newSpiedManager(subscription.Config{Version: versiontest.Profile()}, (&reachAttrReporterSpy{}).report, nil))
		root := h.bridge.Topology().FindByID(0)
		cluster := srv.MatterDescribe().ID
		before := root.ClusterDataVersion(cluster)
		func() {
			defer func() { _ = recover() }() // transport/udp's safeDispatch
			h.invoke(0, cluster, 0, nil)
		}()
		h.bridge.wiring.commitTable().mu.Lock()
		open := len(h.bridge.wiring.commitTable().open)
		h.bridge.wiring.commitTable().mu.Unlock()
		if open != 0 {
			t.Fatalf("%d commit(s) open after the command ended", open)
		}
		if after := root.ClusterDataVersion(cluster); after-before != 1 {
			t.Fatalf("the command's reported change advanced the DataVersion by %d, want 1", after-before)
		}
		before = root.ClusterDataVersion(cluster)
		for range 3 {
			srv.n.Add(1)
			srv.fire(contract.OriginHostSet)
		}
		if after := root.ClusterDataVersion(cluster); after-before != 3 {
			t.Fatalf("three changes after the command advanced the DataVersion by %d, want 3", after-before)
		}
	})
}
