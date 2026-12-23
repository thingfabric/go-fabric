// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package icd_test

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
)

// TestPeerFedObserversRunInOrder: every observer hears of a new peer, in the
// order they were registered, also after one that panics.
func TestPeerFedObserversRunInOrder(t *testing.T) {
	t.Parallel()
	table := icd.NewPeerTable(nil, slog.New(slog.DiscardHandler))
	defer table.Close()
	const observers = 20
	var heard []int
	want := make([]int, 0, observers)
	for i := range observers {
		table.OnPeerFed(func(datatype.NodeID) {
			heard = append(heard, i)
			if i == 3 {
				panic("observer")
			}
		})
		want = append(want, i)
	}
	stop := table.OnPeerFed(func(datatype.NodeID) { t.Error("a stopped observer was called") })
	stop()
	table.AddPeer(icd.Peer{PeerNodeID: 1, Key: make([]byte, 16)}, nil)
	table.AddPeer(icd.Peer{PeerNodeID: 1, Key: make([]byte, 16)}, nil) // no new registration
	if !slices.Equal(heard, want) {
		t.Fatalf("observers ran as %v, want %v", heard, want)
	}
}

// TestCheckInIsTriedInRegistrationOrder: of two peers that share a key the
// one registered first gets the Check-In, and a peer whose registration was
// deleted and made anew counts from the new one, though its wakefulness is
// the old one.
func TestCheckInIsTriedInRegistrationOrder(t *testing.T) {
	t.Parallel()
	table := icd.NewPeerTable(nil, slog.New(slog.DiscardHandler))
	defer table.Close()
	key := bytes.Repeat([]byte{7}, 16)
	var got []datatype.NodeID
	register := func(id datatype.NodeID) {
		table.AddPeer(icd.Peer{PeerNodeID: id, Key: key}, func(c icd.ReceivedCheckIn) { got = append(got, c.PeerNodeID) })
	}
	receive := func(counter uint32) {
		if ok, err := table.ProcessCheckIn(encodeICD(t, key, counter, 300)); !ok || err != nil {
			t.Fatalf("Check-In %d: %v, %v", counter, ok, err)
		}
	}
	register(1)
	register(2)
	receive(1)
	register(1) // the registration's data anew, not its place
	receive(2)
	wakefulness := table.WakefulnessFor(1)
	table.DeletePeer(1)
	if table.WakefulnessFor(1) != nil {
		t.Error("a deleted registration still answers with a wakefulness")
	}
	register(1)
	if table.WakefulnessFor(1) != wakefulness {
		t.Error("the peer came back with another wakefulness")
	}
	receive(3)
	if want := []datatype.NodeID{1, 1, 2}; !slices.Equal(got, want) {
		t.Errorf("Check-Ins went to %v, want %v", got, want)
	}
}

// TestDeletedPeerIsNoPeer: between the end of a registration and the next one
// the table knows the node's wakefulness alone.
func TestDeletedPeerIsNoPeer(t *testing.T) {
	t.Parallel()
	table := icd.NewPeerTable(nil, slog.New(slog.DiscardHandler))
	defer table.Close()
	key := bytes.Repeat([]byte{7}, 16)
	table.AddPeer(icd.Peer{PeerNodeID: 1, Key: key}, nil)
	table.DeletePeer(1)
	if table.HasPeers() {
		t.Error("HasPeers after the only registration was deleted")
	}
	if _, ok := table.PeerFor(1); ok {
		t.Error("PeerFor answers for a deleted registration")
	}
	if err := table.SetPendingKey(1, key); err == nil {
		t.Error("SetPendingKey took a key for a deleted registration")
	}
	if _, err := table.ConfirmKey(1, key, 0); err == nil {
		t.Error("ConfirmKey took a key for a deleted registration")
	}
	if table.RefreshNeeded(1) {
		t.Error("RefreshNeeded for a deleted registration")
	}
	if ok, err := table.ProcessCheckIn(encodeICD(t, key, 1, 300)); ok || err != nil {
		t.Errorf("a Check-In of a deleted registration: %v, %v", ok, err)
	}
	fed := 0
	table.OnPeerFed(func(datatype.NodeID) { fed++ })
	table.AddPeer(icd.Peer{PeerNodeID: 1, Key: key}, nil)
	if fed != 1 {
		t.Errorf("the new registration was announced %d times", fed)
	}
}

// TestCheckInHandlerPanicIsLogged: a handler that panics is logged with its
// peer; the Check-In counts as received.
func TestCheckInHandlerPanicIsLogged(t *testing.T) {
	t.Parallel()
	var logs strings.Builder
	table := icd.NewPeerTable(nil, slog.New(slog.NewTextHandler(&logs, nil)))
	defer table.Close()
	key := bytes.Repeat([]byte{7}, 16)
	table.AddPeer(icd.Peer{PeerNodeID: 11, Key: key}, func(icd.ReceivedCheckIn) { panic("handler") })
	if ok, err := table.ProcessCheckIn(encodeICD(t, key, 1, 300)); !ok || err != nil {
		t.Fatalf("Check-In: %v, %v", ok, err)
	}
	if got := logs.String(); !strings.Contains(got, "icd.peer.checkin_handler_failed") || !strings.Contains(got, "node_id=11") || !strings.Contains(got, "panic=handler") {
		t.Errorf("logged %q", got)
	}
	if p, _ := table.PeerFor(11); p.LastOffset != 1 {
		t.Errorf("last offset %d, want 1", p.LastOffset)
	}
}
