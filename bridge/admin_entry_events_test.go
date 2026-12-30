// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	acdef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store/memstore"
)

var (
	_ contract.AdminEntrySource   = (*core.OperationalCredentials)(nil)
	_ contract.AdminEntryReporter = (*core.AccessControl)(nil)
)

// eventSpy records the events a server emits.
type eventSpy struct {
	mu     sync.Mutex
	events []datatype.EventID
}

func (s *eventSpy) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, _ any, _ contract.EventPriority) {
	if cluster != acdef.ClusterID {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

// recordingOpcreds is the core OperationalCredentials with the hook the
// bridge wires recorded, so the test can run what AddNOC runs.
type recordingOpcreds struct {
	*core.OperationalCredentials
	hook func(entry contract.ACLEntry)
}

func (o *recordingOpcreds) OnAdminEntryInstalled(fn func(entry contract.ACLEntry)) (stop func()) {
	o.hook = fn
	return o.OperationalCredentials.OnAdminEntryInstalled(fn)
}

// opcredsWithoutHook serves OperationalCredentials without
// [contract.AdminEntrySource].
type opcredsWithoutHook struct{ bareGeneralCommissioning }

// MatterDescribe implements [contract.ClusterServer].
func (o opcredsWithoutHook) MatterDescribe() contract.ClusterDescription {
	d := o.bareGeneralCommissioning.MatterDescribe()
	d.ID = 0x003E
	return d
}

// TestAttachRootClustersConnectsTheAdminEntry: on a bridge without the
// node facade, the root's core OperationalCredentials and AccessControl
// are connected by AttachRootClusters — the Administer entry AddNOC
// installs reaches AccessControl, which bumps its DataVersion and emits
// AccessControlEntryChanged — and an OperationalCredentials server
// without the capability beside AccessControl is refused (fail closed).
func TestAttachRootClustersConnectsTheAdminEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := memstore.New()
	ac, err := core.NewAccessControl(ctx, core.AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	spy := &eventSpy{}
	ac.SetMatterEventEmitter(spy)
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: failsafetest.Control(t)})
	if err != nil {
		t.Fatal(err)
	}
	b := newUnstartedBridge(t)
	if err := b.AttachRootClusters([]contract.ClusterServer{opcredsWithoutHook{}, ac}); err == nil {
		t.Fatal("an OperationalCredentials server without AdminEntrySource was attached beside AccessControl")
	}
	rec := &recordingOpcreds{OperationalCredentials: oc}
	if err := b.AttachRootClusters([]contract.ClusterServer{rec, ac}); err != nil {
		t.Fatal(err)
	}
	if rec.hook == nil {
		t.Fatal("AttachRootClusters did not connect OperationalCredentials to AccessControl")
	}
	before := ac.MatterDataVersion()
	rec.hook(contract.ACLEntry{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{0x1234}})
	if ac.MatterDataVersion() == before {
		t.Error("AccessControl's DataVersion did not move for the installed Administer entry")
	}
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.events) != 1 || spy.events[0] != acdef.EventAccessControlEntryChanged {
		t.Fatalf("AccessControl events %v, want one AccessControlEntryChanged", spy.events)
	}
}
