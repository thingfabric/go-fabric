// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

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

// endpointSync is a DatastoreSync that holds the member node's Binding
// list per endpoint, as jf-admin-app's delegate reads it
// (FetchEndpointBindingList, JFADatastoreSync.cpp:1719-1724
// at 043d5633), and records each whole-list write.
type endpointSync struct {
	*trackingSync
	mu2       sync.Mutex
	device    map[uint16][]dsdef.DatastoreEndpointBindingEntryStruct
	fetchErr  error
	writes    []endpointWrite
	writeErr  error
	fetchCall int
	// release, when set, holds every fetch after it read the list until
	// it is closed.
	release chan struct{}
}

type endpointWrite struct {
	nodeID   datatype.NodeID
	endpoint datatype.EndpointNumber
	entries  []dsdef.DatastoreEndpointBindingEntryStruct
}

func newEndpointSync() *endpointSync {
	return &endpointSync{trackingSync: newTrackingSync(), device: map[uint16][]dsdef.DatastoreEndpointBindingEntryStruct{}}
}

func (s *endpointSync) FetchEndpointBindingList(_ context.Context, _ datatype.NodeID, ep datatype.EndpointNumber) ([]dsdef.DatastoreEndpointBindingEntryStruct, error) {
	s.mu2.Lock()
	defer s.mu2.Unlock()
	s.fetchCall++
	if s.fetchErr != nil {
		return nil, s.fetchErr
	}
	list, release := slices.Clone(s.device[uint16(ep)]), s.release
	if release != nil {
		s.mu2.Unlock()
		<-release
		s.mu2.Lock()
	}
	return list, nil
}

func (s *endpointSync) SyncEndpointBindings(_ context.Context, nodeID datatype.NodeID, ep datatype.EndpointNumber, entries []dsdef.DatastoreEndpointBindingEntryStruct) error {
	s.mu2.Lock()
	defer s.mu2.Unlock()
	if s.writeErr != nil {
		return s.writeErr
	}
	s.writes = append(s.writes, endpointWrite{nodeID: nodeID, endpoint: ep, entries: slices.Clone(entries)})
	s.device[uint16(ep)] = slices.Clone(entries)
	return nil
}

// nodeWithEndpointSync is nodeWithEndpoint over an endpointSync.
func nodeWithEndpointSync(t *testing.T, s *endpointSync) *Datastore {
	t.Helper()
	d := newStore(t, s)
	mustOK(t, d.AddPendingNode(t.Context(), 123, "controller-a"))
	d.addEndpointEntry(t.Context(), 1, 123, "endpoint-a")
	return d
}

func (s *endpointSync) lastWrite(t *testing.T) endpointWrite {
	t.Helper()
	s.mu2.Lock()
	defer s.mu2.Unlock()
	if len(s.writes) == 0 {
		t.Fatal("no SyncEndpointBindings call")
	}
	return s.writes[len(s.writes)-1]
}

// TestEndpointBindingSyncAppendsToFetchedList: the add of a binding
// reaches the port as the endpoint's current list plus the entry (JFADatastoreSync.cpp:1721-1738 at
// 043d5633); the entry commits.
func TestEndpointBindingSyncAppendsToFetchedList(t *testing.T) {
	s := newEndpointSync()
	existing := dsdef.DatastoreBindingTargetStruct{Node: ptr[datatype.NodeID](0x2222), Endpoint: ptr[datatype.EndpointNumber](3)}
	s.device[1] = []dsdef.DatastoreEndpointBindingEntryStruct{{EndpointId: 1, Binding: existing}}
	d := nodeWithEndpointSync(t, s)
	added := dsdef.DatastoreBindingTargetStruct{Node: ptr[datatype.NodeID](0x1111), Endpoint: ptr[datatype.EndpointNumber](2)}
	mustOK(t, d.AddBindingToEndpointForNode(t.Context(), 123, 1, added))
	w := s.lastWrite(t)
	if w.nodeID != 123 || w.endpoint != 1 || len(w.entries) != 2 || !bindingMatches(w.entries[0].Binding, existing) || !bindingMatches(w.entries[1].Binding, added) {
		t.Fatalf("SyncEndpointBindings(%d, %d, %+v)", w.nodeID, w.endpoint, w.entries)
	}
	b := d.EndpointBindingList()
	if len(b) != 1 || b[0].StatusEntry.State != stateCommitted {
		t.Fatalf("EndpointBindingList = %+v", b)
	}
	if e := w.entries[1]; e.StatusEntry.State != statePending || e.ListId != b[0].ListId || e.NodeId != 123 {
		t.Fatalf("the datastore's entry travels as it is, Pending: %+v", e)
	}
}

// TestEndpointBindingSyncRemovesByTarget: the remove of a binding writes
// the endpoint's list without the entries whose target matches — the
// node's entries carry no list id, so the match is by value
// (ApplyBindingEdit, JFADatastoreSync.cpp:1735-1736 at 043d5633): node,
// group, endpoint and cluster (BindingTargetValueEquals,
// src/app/server/JointFabricDatastore.cpp:2529-2581 at 043d5633); the
// last binding's removal writes the empty list
// (TargetStruct, JFADatastoreSync.cpp:684-685 at 043d5633).
func TestEndpointBindingSyncRemovesByTarget(t *testing.T) {
	s := newEndpointSync()
	d := nodeWithEndpointSync(t, s)
	keep := dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](10)}
	gone := dsdef.DatastoreBindingTargetStruct{Node: ptr[datatype.NodeID](0x3333), Endpoint: ptr[datatype.EndpointNumber](1), Cluster: ptr[datatype.ClusterID](6)}
	mustOK(t, d.AddBindingToEndpointForNode(t.Context(), 123, 1, keep))
	mustOK(t, d.AddBindingToEndpointForNode(t.Context(), 123, 1, gone))
	// The node holds the binding twice, without list ids: both go.
	s.mu2.Lock()
	s.device[1] = []dsdef.DatastoreEndpointBindingEntryStruct{{EndpointId: 1, Binding: keep}, {EndpointId: 1, Binding: gone}, {EndpointId: 1, Binding: gone}}
	s.mu2.Unlock()
	var listID uint16
	for _, e := range d.EndpointBindingList() {
		if bindingMatches(e.Binding, gone) {
			listID = e.ListId
		}
	}
	mustOK(t, d.RemoveBindingFromEndpointForNode(t.Context(), listID, 123, 1))
	w := s.lastWrite(t)
	if w.endpoint != 1 || len(w.entries) != 1 || !bindingMatches(w.entries[0].Binding, keep) {
		t.Fatalf("SyncEndpointBindings(%d, %d, %+v)", w.nodeID, w.endpoint, w.entries)
	}
	b := d.EndpointBindingList()
	if len(b) != 1 || !bindingMatches(b[0].Binding, keep) {
		t.Fatalf("EndpointBindingList = %+v", b)
	}
	mustOK(t, d.RemoveBindingFromEndpointForNode(t.Context(), b[0].ListId, 123, 1))
	if w := s.lastWrite(t); len(w.entries) != 0 || w.entries == nil {
		t.Fatalf("the last removal writes the empty list, got %#v", w.entries)
	}
	if b := d.EndpointBindingList(); len(b) != 0 {
		t.Fatalf("EndpointBindingList = %+v", b)
	}
}

// TestEndpointBindingSyncFetchFailureIsRecorded: a fetch that fails is the
// sync's error, nothing is written and the entry records it for the next
// RefreshNode, as jf-admin-app ends the sync
// (JFADatastoreSync.cpp:1727-1733 at 043d5633).
func TestEndpointBindingSyncFetchFailureIsRecorded(t *testing.T) {
	s := newEndpointSync()
	s.fetchErr = errors.New("node unreachable")
	d := nodeWithEndpointSync(t, s)
	err := d.AddBindingToEndpointForNode(t.Context(), 123, 1, dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](10)})
	if !errors.Is(err, ErrSync) || !errors.Is(err, s.fetchErr) {
		t.Fatalf("AddBindingToEndpointForNode = %v", err)
	}
	s.mu2.Lock()
	writes := len(s.writes)
	s.mu2.Unlock()
	if writes != 0 {
		t.Fatalf("%d SyncEndpointBindings calls after a failed fetch", writes)
	}
	b := d.EndpointBindingList()
	if len(b) != 1 || b[0].StatusEntry.State != stateCommitFailed || b[0].StatusEntry.FailureCode != contract.StatusFailure {
		t.Fatalf("EndpointBindingList = %+v", b)
	}
	// So does a write that fails.
	s.mu2.Lock()
	s.fetchErr, s.writeErr = nil, errors.New("write refused")
	s.device[1] = []dsdef.DatastoreEndpointBindingEntryStruct{{EndpointId: 1, Binding: b[0].Binding}}
	s.mu2.Unlock()
	err = d.RemoveBindingFromEndpointForNode(t.Context(), b[0].ListId, 123, 1)
	if !errors.Is(err, ErrSync) || !errors.Is(err, s.writeErr) {
		t.Fatalf("RemoveBindingFromEndpointForNode = %v", err)
	}
	if b := d.EndpointBindingList(); len(b) != 1 || b[0].StatusEntry.State != stateCommitFailed {
		t.Fatalf("EndpointBindingList = %+v", b)
	}
}

// TestEndpointBindingSyncCommandPushesAfterAnswer: the command path takes
// the same merge once the answer is out (Datastore.Wait).
func TestEndpointBindingSyncCommandPushesAfterAnswer(t *testing.T) {
	s := newEndpointSync()
	d := nodeWithEndpointSync(t, s)
	req := dsdef.AddBindingToEndpointForNodeRequest{NodeId: 123, EndpointId: 1, Binding: dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](10)}}
	if st := invoke(t, d, dsdef.CmdAddBindingToEndpointForNode, req); st != contract.StatusSuccess {
		t.Fatalf("AddBindingToEndpointForNode = %v", st)
	}
	w := s.lastWrite(t)
	if w.nodeID != 123 || w.endpoint != 1 || len(w.entries) != 1 {
		t.Fatalf("SyncEndpointBindings(%d, %d, %+v)", w.nodeID, w.endpoint, w.entries)
	}
}

// TestEndpointBindingSyncSerialisesPushesPerEndpoint: two binding adds to
// one endpoint in flight at once both land in the node's list — the second
// push's fetch waits for the first push's write, where two fetches of the
// same list would each write it with only their own entry.
func TestEndpointBindingSyncSerialisesPushesPerEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newEndpointSync()
		d := nodeWithEndpointSync(t, s)
		s.release = make(chan struct{})
		a := dsdef.DatastoreBindingTargetStruct{Node: ptr[datatype.NodeID](0x1111), Endpoint: ptr[datatype.EndpointNumber](2)}
		b := dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](10)}
		errs := make(chan error, 2)
		for _, target := range []dsdef.DatastoreBindingTargetStruct{a, b} {
			go func() { errs <- d.AddBindingToEndpointForNode(t.Context(), 123, 1, target) }()
		}
		synctest.Wait()
		s.mu2.Lock()
		fetches := s.fetchCall
		s.mu2.Unlock()
		if fetches != 1 {
			t.Fatalf("%d fetches in flight on one endpoint, want 1", fetches)
		}
		close(s.release)
		mustOK(t, <-errs)
		mustOK(t, <-errs)
		w := s.lastWrite(t)
		if len(w.entries) != 2 ||
			!slices.ContainsFunc(w.entries, func(e dsdef.DatastoreEndpointBindingEntryStruct) bool { return bindingMatches(e.Binding, a) }) ||
			!slices.ContainsFunc(w.entries, func(e dsdef.DatastoreEndpointBindingEntryStruct) bool { return bindingMatches(e.Binding, b) }) {
			t.Fatalf("the node's list after two concurrent adds = %+v, want both", w.entries)
		}
		for _, e := range d.EndpointBindingList() {
			if e.StatusEntry.State != stateCommitted {
				t.Fatalf("EndpointBindingList = %+v, want both committed", d.EndpointBindingList())
			}
		}
	})
}
