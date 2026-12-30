// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// readCountingCounter counts the reads it answers; timed names its command
// in the description as one that needs a timed interaction.
type readCountingCounter struct {
	fencedCounter
	reads atomic.Int32
	timed bool
}

func (s *readCountingCounter) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	s.reads.Add(1)
	return s.fencedCounter.MatterRead(ctx, attr)
}

func (s *readCountingCounter) MatterDescribe() contract.ClusterDescription {
	d := s.fencedCounter.MatterDescribe()
	if s.timed {
		d.TimedCommands = []datatype.CommandID{0}
	}
	return d
}

func (s *readCountingCounter) ran() uint8 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// invokeCounter runs command 0 of srv's cluster for subject as the bridge
// does — concrete, wildcard or as a group command — with its commit.
func invokeCounter(t *testing.T, srv *readCountingCounter, acl endpointpkg.ACLLister, subject contract.Subject, wildcard bool) {
	t.Helper()
	ep := &endpointpkg.Endpoint{Version: versiontest.Profile(), ID: 7, DeviceType: 0x010A, SourceKey: endpointpkg.StringKey("r"), Scope: "s", Source: fencedSource{srv: srv}}
	b := newReachabilityBridge(t, ep)
	attachSpied(b, newSpiedManager(subscription.Config{Version: versiontest.Profile()}, (&reachAttrReporterSpy{}).report, nil))
	d := endpointpkg.NewTopologyDispatcher(b.Topology())
	d.SetACLLister(acl)
	ctx := contract.WithSubject(t.Context(), subject)
	var path im.CommandPath = im.ConcreteCommandPath{Endpoint: 7, Cluster: 0xFFF1FC08}
	if wildcard {
		path = im.WildcardCommandPath{Cluster: 0xFFF1FC08}
	}
	req := im.InvokeRequest{Invokes: []im.CommandInvocation{{Path: path}}}
	srv.reads.Store(0)
	if subject.IsGroup() {
		b.handleGroupInvoke(ctx, d, subject, req)
		return
	}
	before := b.snapshotInvokedClusters(ctx, d, req)
	im.HandleInvokeRequest(ctx, d, subject, req)
	b.reportInvokeChanges(ctx, d, before)
}

// TestARefusedCommandReadsNoServer: a command its sender holds no privilege
// for drives no read of the server it names, concrete, wildcard or in a
// group; one with the privilege runs and has its change compared.
func TestARefusedCommandReadsNoServer(t *testing.T) {
	t.Parallel()
	operate := contract.ACLEntry{FabricIndex: 1, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE}
	node := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111}
	group := contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 1, Group: contract.GroupSubject{GroupID: 1, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{7}}}
	inBubble(t, func(t *testing.T) {
		for _, wildcard := range []bool{false, true} {
			srv := &readCountingCounter{}
			invokeCounter(t, srv, aclEntries{}, node, wildcard)
			if n := srv.reads.Load(); n != 0 || srv.ran() != 0 {
				t.Errorf("refused, wildcard %t: %d reads, command ran %d times; want none", wildcard, n, srv.ran())
			}
			srv = &readCountingCounter{}
			invokeCounter(t, srv, aclEntries{operate}, node, wildcard)
			if n := srv.reads.Load(); n == 0 || srv.ran() != 1 {
				t.Errorf("granted, wildcard %t: %d reads, command ran %d times; want the comparison's and 1", wildcard, n, srv.ran())
			}
		}
		srv := &readCountingCounter{}
		invokeCounter(t, srv, aclEntries{}, group, true)
		if n := srv.reads.Load(); n != 0 || srv.ran() != 0 {
			t.Errorf("refused group command: %d reads, command ran %d times; want none", n, srv.ran())
		}
	})
}

// TestAGroupCommandHonoursTheServersTimedQuality: a command the server's own
// description names as timed does not run for a group, which has no timed
// interaction, as it does not run for a node without one.
func TestAGroupCommandHonoursTheServersTimedQuality(t *testing.T) {
	t.Parallel()
	group := contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 1, Group: contract.GroupSubject{GroupID: 1, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{7}}}
	operate := contract.ACLEntry{FabricIndex: 1, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeGroup, Subjects: []uint64{1}}
	inBubble(t, func(t *testing.T) {
		for _, timed := range []bool{false, true} {
			srv := &readCountingCounter{timed: timed}
			invokeCounter(t, srv, aclEntries{operate}, group, true)
			if srv.ran() == 0 != timed {
				t.Errorf("timed %t: the command ran %d times", timed, srv.ran())
			}
		}
	})
}

// aclEntries is a fixed ACL.
type aclEntries []contract.ACLEntry

func (a aclEntries) ListACL(context.Context, datatype.FabricIndex) ([]contract.ACLEntry, error) {
	return a, nil
}
