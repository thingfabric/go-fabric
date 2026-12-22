// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestSetAttributesKeptInsideAnOpenWindow (N1, decision 689; public since
// the owner's decision of 2026-12-07): a Set from another goroutine while a
// controller write's window is open joins that write's commit, and the
// write tells its notifications once it left the window. keep runs under
// the server's lock, in the hold that stores the values and queues the
// notification, so the write cannot tell a listener of the Set before keep
// ran — for the Server's form and for the Tx's, whose Set joins the
// write's commit too (tx_stored_order_test.go). keep releases the write
// itself, so a keep outside the lock would let the write tell the change
// first: the test measures the order, it does not assume it.
func TestSetAttributesKeptInsideAnOpenWindow(t *testing.T) {
	t.Parallel()
	forms := map[string]func(srv *specserver.Server, keep func()) error{
		"Server": func(srv *specserver.Server, keep func()) error {
			return srv.SetAttributesKept(context.Background(), contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}, keep)
		},
		"Tx": func(srv *specserver.Server, keep func()) error {
			tx := srv.Begin(context.Background())
			defer tx.Commit()
			if err := tx.SetAttributesKept(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(101))}, func() {
				t.Error("a refused Set ran keep")
			}); err == nil {
				t.Error("Condition 101 accepted, want the bound's refusal")
			}
			return tx.SetAttributesKept(contract.OriginHostSet, hepa.Patch{Condition: new(uint8(41))}, keep)
		},
	}
	for name, set := range forms {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sink := &funcSink{}
			srv := hepaServer(t, specserver.Config{Sink: sink})
			windowOpen, release := make(chan struct{}), make(chan struct{})
			sink.fn = func(context.Context, datatype.AttributeID, any) error {
				close(windowOpen)
				<-release
				return nil
			}
			var keptDone atomic.Bool
			told := make(chan bool, 4) // keptDone when the Set's change is told
			srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
				if slices.Contains(c.Attributes, hepa.AttrCondition) {
					told <- keptDone.Load()
				}
			})
			writeDone := make(chan error, 1)
			go func() {
				_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime, uint32(1000))
				writeDone <- err
			}()
			<-windowOpen
			keep := func() {
				// The writer waits in its Sink and holds no lock: the
				// server's lock is held here only when keep runs under it.
				locked := specserver.ServerLockedForTests(srv)
				close(release)
				if !locked {
					t.Error("keep ran outside the server's lock")
					// The write may now leave its window and tell its
					// commit's notifications, this Set's among them: wait.
					v := <-told
					told <- v
				}
				keptDone.Store(true)
			}
			if err := set(srv, keep); err != nil {
				t.Fatal(err)
			}
			if err := <-writeDone; err != nil {
				t.Fatal(err)
			}
			select {
			case done := <-told:
				if !done {
					t.Error("the listener was told of the Set before keep ran")
				}
			default:
				t.Fatal("the write's commit never told the Set's change")
			}
			select {
			case <-told:
				t.Error("the Set's change was told twice")
			default:
			}
		})
	}
}
