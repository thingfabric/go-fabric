// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright Project CHIP Authors, Apache-2.0.

package jointfabric

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// nodeBindingSync is a member node whose Binding lists both writes reach:
// a push's whole-endpoint write (SyncEndpointBindings) and a refresh's
// whole-node write (SyncBindings, which leaves an endpoint it names no
// entry for empty). The first fetch a test arms waits after it read the
// list until released.
type nodeBindingSync struct {
	*trackingSync
	mu2      sync.Mutex
	device   map[uint16][]dsdef.DatastoreEndpointBindingEntryStruct
	writeErr error
	hold     chan struct{}
	held     chan struct{}
}

func (s *nodeBindingSync) FetchEndpointBindingList(_ context.Context, _ datatype.NodeID, ep datatype.EndpointNumber) ([]dsdef.DatastoreEndpointBindingEntryStruct, error) {
	s.mu2.Lock()
	list, hold, held := slices.Clone(s.device[uint16(ep)]), s.hold, s.held
	s.hold = nil
	s.mu2.Unlock()
	if hold != nil {
		close(held)
		<-hold
	}
	return list, nil
}

func (s *nodeBindingSync) SyncEndpointBindings(_ context.Context, _ datatype.NodeID, ep datatype.EndpointNumber, entries []dsdef.DatastoreEndpointBindingEntryStruct) error {
	s.mu2.Lock()
	defer s.mu2.Unlock()
	if s.writeErr != nil {
		return s.writeErr
	}
	s.device[uint16(ep)] = slices.Clone(entries)
	return nil
}

func (s *nodeBindingSync) SyncBindings(_ context.Context, _ datatype.NodeID, entries []dsdef.DatastoreEndpointBindingEntryStruct) error {
	s.mu2.Lock()
	defer s.mu2.Unlock()
	for ep := range s.device {
		s.device[ep] = nil
	}
	for _, e := range entries {
		s.device[uint16(e.EndpointId)] = append(s.device[uint16(e.EndpointId)], e)
	}
	return nil
}

// TestRefreshAndBindingPushDoNotLoseAWrite: a binding push to a node and
// that node's refresh run at once. The refresh does not start while the
// push has the node: it answers BUSY, and the administrator's repeat erases
// the binding whose removal failed.
func TestRefreshAndBindingPushDoNotLoseAWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s := &nodeBindingSync{trackingSync: newTrackingSync(), device: map[uint16][]dsdef.DatastoreEndpointBindingEntryStruct{}}
		s.endpointsToFetch = []dsdef.DatastoreEndpointEntryStruct{{EndpointId: 1}}
		d := newStore(t, s)
		mustOK(t, d.AddPendingNode(ctx, 123, "controller-a"))
		d.addEndpointEntry(ctx, 1, 123, "endpoint-a")
		b := dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](10)}
		c := dsdef.DatastoreBindingTargetStruct{Node: ptr[datatype.NodeID](0x1111), Endpoint: ptr[datatype.EndpointNumber](2)}
		mustOK(t, d.AddBindingToEndpointForNode(ctx, 123, 1, b))
		// B's removal cannot reach the node: it stays DeletePending in the
		// datastore and on the node, for the refresh to erase.
		var listID uint16
		for _, e := range d.EndpointBindingList() {
			listID = e.ListId
		}
		s.mu2.Lock()
		s.writeErr = errors.New("node unreachable")
		s.mu2.Unlock()
		if err := d.RemoveBindingFromEndpointForNode(ctx, listID, 123, 1); err == nil {
			t.Fatal("the removal's push succeeded against an unreachable node")
		}
		s.mu2.Lock()
		s.writeErr = nil
		s.hold, s.held = make(chan struct{}), make(chan struct{})
		hold, held := s.hold, s.held
		s.mu2.Unlock()

		pushed := make(chan error, 1)
		go func() { pushed <- d.AddBindingToEndpointForNode(ctx, 123, 1, c) }()
		<-held // the push read the node's list, B still on it
		if err := d.RefreshNode(ctx, 123); statusOf(err) != contract.StatusBusy {
			t.Errorf("RefreshNode beside a push = %v, want BUSY", err)
		}
		close(hold)
		mustOK(t, <-pushed)
		mustOK(t, d.RefreshNode(ctx, 123))

		s.mu2.Lock()
		onNode := slices.Clone(s.device[1])
		s.mu2.Unlock()
		if slices.ContainsFunc(onNode, func(e dsdef.DatastoreEndpointBindingEntryStruct) bool { return bindingMatches(e.Binding, b) }) {
			t.Errorf("the node's list %+v holds the binding the refresh erased", onNode)
		}
		if !slices.ContainsFunc(onNode, func(e dsdef.DatastoreEndpointBindingEntryStruct) bool { return bindingMatches(e.Binding, c) }) {
			t.Errorf("the node's list %+v lacks the binding the push added", onNode)
		}
		if slices.ContainsFunc(d.EndpointBindingList(), func(e dsdef.DatastoreEndpointBindingEntryStruct) bool { return bindingMatches(e.Binding, b) }) {
			t.Errorf("EndpointBindingList %+v still holds the erased binding", d.EndpointBindingList())
		}
	})
}

// TestBindingPushAfterARefreshThatDeliveredIt: a binding added while its
// node is refreshed is written by the refresh with the node's whole list;
// its own sync, queued behind the refresh, does not write it a second time.
func TestBindingPushAfterARefreshThatDeliveredIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s := &nodeBindingSync{trackingSync: newTrackingSync(), device: map[uint16][]dsdef.DatastoreEndpointBindingEntryStruct{}}
		s.endpointsToFetch = []dsdef.DatastoreEndpointEntryStruct{{EndpointId: 1}}
		d := newStore(t, s)
		mustOK(t, d.AddPendingNode(ctx, 123, "controller-a"))
		d.addEndpointEntry(ctx, 1, 123, "endpoint-a")
		x := dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](10)}
		s.hold, s.held = make(chan struct{}), make(chan struct{})
		hold := s.hold
		errs := make(chan error, 2)
		go func() { errs <- d.RefreshNode(ctx, 123) }()
		<-s.held
		go func() { errs <- d.AddBindingToEndpointForNode(ctx, 123, 1, x) }()
		synctest.Wait()
		close(hold)
		mustOK(t, <-errs)
		mustOK(t, <-errs)
		s.mu2.Lock()
		onNode := slices.Clone(s.device[1])
		s.mu2.Unlock()
		if len(onNode) != 1 || !bindingMatches(onNode[0].Binding, x) {
			t.Errorf("the node's list %+v, want the binding once", onNode)
		}
		if b := d.EndpointBindingList(); len(b) != 1 || b[0].StatusEntry.State != stateCommitted {
			t.Errorf("EndpointBindingList = %+v", b)
		}
	})
}
