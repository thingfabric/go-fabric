// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// allowAll is an access control list that grants everything.
type allowAll struct{}

func (allowAll) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusSuccess
}

// TestReusedFabricIndexReadsNoEventOfTheFormerFabric: an ACL change of a
// fabric whose event is still to be told while the fabric is removed leaves
// no event in the log for the next fabric at the index.
func TestReusedFabricIndexReadsNoEventOfTheFormerFabric(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	db := openDB(t, filepath.Join(t.TempDir(), "node.db"))
	n := newNode(t, minimalConfig(db))
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	if _, err := c.Commission(ctx); err != nil {
		t.Fatalf("Commission: %v", err)
	}
	fi := c.FabricIndex()

	// The observer holds up the first Extension event, the second waits.
	telling, gate := make(chan struct{}), make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	defer open()
	hold := sync.OnceFunc(func() { close(telling); <-gate })
	n.Observe(node.Observers{OnEvent: func(_ context.Context, ev node.Event) {
		if ev.Cluster == acldef.ClusterID && ev.Event == acldef.EventAccessControlExtensionChanged {
			hold()
		}
	}})
	ac := n.Root().AccessControl
	var calls sync.WaitGroup
	write := func(data ...byte) {
		calls.Go(func() {
			wctx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fi, FabricFiltered: true, NodeID: 1})
			if _, err := ac.MatterWrite(wctx, acldef.AttrExtension, []acldef.AccessControlExtensionStruct{{Data: data}}); err != nil {
				t.Errorf("write Extension: %v", err)
			}
		})
	}
	write(0x17, 0x18)
	<-telling
	write(0x17, 0x24, 0x01, 0x01, 0x18) // one member, tagged
	waitLive(t, "the second write to be stored", func() bool {
		v, _ := ac.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), acldef.AttrExtension)
		l, _ := v.([]acldef.AccessControlExtensionStruct)
		return len(l) == 1 && len(l[0].Data) == 5
	})
	calls.Go(func() {
		if err := n.RemoveFabric(ctx, fi); err != nil {
			t.Errorf("RemoveFabric: %v", err)
		}
	})
	// The removal has taken the fabric's entry and is on its way to the event
	// log, or past it when nothing holds it up: the event comes after it.
	waitLive(t, "the removal to drop the Extension entry", func() bool {
		v, _ := ac.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), acldef.AttrExtension)
		l, _ := v.([]acldef.AccessControlExtensionStruct)
		return len(l) == 0
	})
	open()
	calls.Wait()

	if err := store.New(db).SetMetadataCounter(ctx, "next_fabric_index", uint64(fi)); err != nil {
		t.Fatal(err)
	}
	waitLive(t, "the window to reopen", func() bool { return n.Window().Open })
	opts := commissionerOptions()
	opts.FabricID, opts.Seed = testFabricID+1, 9
	again := bridgetest.Dial(t, n.Bridge().LocalAddr(), opts)
	if _, err := again.Commission(ctx); err != nil {
		t.Fatalf("Commission again: %v", err)
	}
	if again.FabricIndex() != fi {
		t.Fatalf("the second fabric took index %d, want the reused %d", again.FabricIndex(), fi)
	}
	reader := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fi, NodeID: 1, FabricFiltered: true}
	_, events := im.NewEventReports(ctx, im.EventReadAuthorizer{Checker: allowAll{}, Subject: reader}, n.Bridge().EventLog(),
		[]im.ConcreteEventPath{{Cluster: acldef.ClusterID, HasCluster: true, Event: acldef.EventAccessControlExtensionChanged, HasEvent: true}}, nil)
	if len(events) != 0 {
		t.Errorf("the new fabric reads %d Extension events of the removed one: %+v", len(events), events)
	}
}
