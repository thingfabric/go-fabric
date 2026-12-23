// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	avdef "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// reentry arms a change observer that runs the next call it is given
// once, synchronously, from inside the change it is told of — the
// module's contract: an observer may call the server back
// (specserver.AroundStore, server.go).
type reentry struct {
	mu   sync.Mutex
	next func(ctx context.Context) error
	err  error
	ran  bool
}

func observe(srv contract.AttributeChangeNotifier) *reentry {
	r := &reentry{}
	srv.OnAttributeChange(func(ctx context.Context, _ contract.Change) {
		r.mu.Lock()
		fn := r.next
		r.next = nil
		r.mu.Unlock()
		if fn == nil {
			return
		}
		err := fn(ctx)
		r.mu.Lock()
		r.err, r.ran = err, true
		r.mu.Unlock()
	})
	return r
}

// run arms back, runs call and fails when call does not return within
// go test's -timeout — a lock held across the telling deadlocks it — or when
// back did not run or failed.
func (r *reentry) run(t *testing.T, what string, back func(ctx context.Context) error, call func() error) {
	t.Helper()
	r.mu.Lock()
	r.next, r.err, r.ran = back, nil, false
	r.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- call() }()
	// No wall-clock guard (clock.TestSleepRatchet): a deadlock leaves this
	// receive blocked until go test's -timeout, whose goroutine dump names
	// the lock held across the telling.
	if err := <-done; err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ran || r.err != nil {
		t.Fatalf("%s: the observer's call ran %v, err %v", what, r.ran, r.err)
	}
}

// commandErr is a command's error, nil for SUCCESS.
func commandErr(_ any, st contract.Status) error {
	if st == contract.StatusSuccess {
		return nil
	}
	return fmt.Errorf("status %s", st)
}

// TestCameraObserverCallsBack: an observer of a change each server makes
// under its publication lock — and under its command serialisation, for a
// command — calls back into the server from inside the change: a host
// setter, which takes the publication lock, or a command, which takes the
// command serialisation.
func TestCameraObserverCallsBack(t *testing.T) { //nolint:funlen // one step per server
	t.Parallel()
	bg := context.Background()
	t.Run("Requestor", func(t *testing.T) {
		t.Parallel()
		r := newRequestor(t, nil)
		o := observe(r)
		s7, s8 := makeSession(withID(7)), makeSession(withID(8))
		o.run(t, "UpsertSession", func(ctx context.Context) error {
			return r.UpsertSession(ctx, s8)
		}, func() error { return r.UpsertSession(bg, s7) })
		if n := len(r.Sessions()); n != 2 {
			t.Fatalf("%d sessions, want the observer's too", n)
		}
		o.run(t, "End", func(ctx context.Context) error {
			r.RemoveSession(ctx, wrdef.KeyOf(s8))
			return nil
		}, func() error { return end(r, s7.FabricIndex, s7.PeerNodeId, 7) })
		if n := len(r.Sessions()); n != 0 {
			t.Fatalf("%d sessions, want none", n)
		}
	})
	t.Run("Provider", func(t *testing.T) {
		t.Parallel()
		p, _, _ := capProvider(t, 0, 0)
		o := observe(p)
		o.run(t, "UpsertSession", func(ctx context.Context) error {
			p.RemoveSession(ctx, 7)
			return nil
		}, func() error { return p.UpsertSession(bg, hostSession(7, 1)) })
		if n := len(p.Sessions()); n != 0 {
			t.Fatalf("%d sessions, want the observer's removal", n)
		}
		o.run(t, "ProvideOffer", func(ctx context.Context) error {
			_, err := p.MatterInvoke(peer(1, 0x55), wpdef.CmdProvideOffer, newSessionOffer())
			return err
		}, func() error {
			_, err := p.MatterInvoke(peer(1, 0x55), wpdef.CmdProvideOffer, newSessionOffer())
			return err
		})
		if n := len(p.Sessions()); n != 2 {
			t.Fatalf("%d sessions, want the command's and the observer's", n)
		}
	})
	t.Run("AvSettings", func(t *testing.T) {
		t.Parallel()
		a := newAvSettings(t)
		o := observe(a)
		pan, tilt, zoom := testPan, testTilt, testZoom
		o.run(t, "SetPosition", func(ctx context.Context) error {
			return a.SetPosition(ctx, &pan, &tilt, &zoom)
		}, func() error { return a.SetPosition(bg, &tilt, &pan, nil) })
		wantPosition(t, a, testPan, testTilt, testZoom)
		if err := a.AddMoveCapableVideoStream(bg, 1, fullHD); err != nil {
			t.Fatal(err)
		}
		dx := int16(10)
		move := avdef.DptzRelativeMoveRequest{VideoStreamId: 1, DeltaX: &dx}
		o.run(t, "DptzRelativeMove", func(ctx context.Context) error {
			_, err := a.MatterInvoke(contract.WithSubject(ctx, contract.InternalSubject()), avdef.CmdDptzRelativeMove, move)
			return err
		}, func() error { return invokeAv(a, avdef.CmdDptzRelativeMove, move) })
	})
	t.Run("AvStream", func(t *testing.T) {
		t.Parallel()
		a, _ := newChipAvStream(t)
		o := observe(a)
		o.run(t, "SetAttributes", func(ctx context.Context) error {
			return a.SetAttributes(ctx, specbase.Values{csdef.AttrSoftLivestreamPrivacyModeEnabled: true})
		}, func() error {
			return a.SetAttributes(bg, specbase.Values{csdef.AttrSoftLivestreamPrivacyModeEnabled: false})
		})
		o.run(t, "AudioStreamAllocate", func(ctx context.Context) error {
			return commandErr(invokeStream(a, csdef.CmdSnapshotStreamAllocate, snapshotAllocate()))
		}, func() error { return commandErr(invokeStream(a, csdef.CmdAudioStreamAllocate, audioAllocate())) })
	})
	t.Run("Zones", func(t *testing.T) {
		t.Parallel()
		z, _ := newChipZones(t, twoDUser)
		o := observe(z)
		o.run(t, "CreateTwoDCartesianZone", func(context.Context) error {
			return commandErr(invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, createZoneRequest("Zone Two", triangle(100))))
		}, func() error {
			return commandErr(invokeZones(z, zmdef.CmdCreateTwoDCartesianZone, createZoneRequest("Zone One", triangle(0))))
		})
	})
	t.Run("PushTransport", func(t *testing.T) {
		t.Parallel()
		p, _ := newPush(t)
		o := observe(p)
		allocate := func(ctx context.Context) error {
			_, err := p.MatterInvoke(peer(2, 0x56), padef.CmdAllocatePushTransport, padef.AllocatePushTransportRequest{TransportOptions: motionOptions()})
			return err
		}
		o.run(t, "AllocatePushTransport", allocate, func() error { return allocate(bg) })
		if n := len(p.Connections()); n != 2 {
			t.Fatalf("%d connections, want the command's and the observer's", n)
		}
	})
}
