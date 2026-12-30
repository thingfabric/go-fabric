// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"net"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/channel"
)

// supersessionRegistry is a session lookup that knows the live sessions and
// their subjects, as the node's registry adapter does.
type supersessionRegistry struct {
	*OperationalSessionLookup // nil: knows no session

	mu       sync.Mutex
	live     map[uint16]bool
	subjects map[uint16]datatype.NodeID
	// fabrics overrides the fabric a live session resolves to (default 1).
	fabrics map[datatype.SessionID]uint8
	// pase names the live sessions established over PASE.
	pase map[uint16]bool
}

func (r *supersessionRegistry) Lookup(id datatype.SessionID) (*channel.Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.live[uint16(id)] {
		return nil, false
	}
	s, err := channel.New(channel.Config{EncryptKey: make([]byte, 16), DecryptKey: make([]byte, 16)})
	return s, err == nil
}

func (r *supersessionRegistry) DescriptorFor(id datatype.SessionID) (SessionDescriptor, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := SessionDescriptor{AuthMode: datatype.AuthModeCASE, Fabric: 1, PeerNodeID: r.subjects[uint16(id)]}
	if idx, ok := r.fabrics[id]; ok {
		d.Fabric = datatype.FabricIndex(idx)
	}
	if r.pase[uint16(id)] {
		d.AuthMode = datatype.AuthModePASE
	}
	return d, r.live[uint16(id)]
}

// TestSessionSupersededGuards: Bridge.SessionSuperseded, as a host without
// node wires it, closes what it moved onto a newer session that closed
// before the move ran — its close hook may have run first — and moves
// nothing onto a session of another subject, which only a re-allocated id
// could name.
func TestSessionSupersededGuards(t *testing.T) {
	t.Parallel()
	const former, newer uint16 = 50, 51
	const subject datatype.NodeID = 0xBBBB4444
	setup := func(t *testing.T, reg *supersessionRegistry) (*Bridge, *subscription.Subscription) {
		t.Helper()
		b := newStartedBridge(t)
		b.AttachSessionLookup(reg)
		m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(m)
		sub, err := m.Subscribe(subscription.SubscribeArgs{
			FabricIndex: 1, PeerNodeID: subject, SessionID: datatype.SessionID(former), MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		b.plantTarget(sub.ID, subTarget{
			src:       routeOf(&net.UDPAddr{IP: net.IPv6loopback, Port: 5540}),
			sessionID: datatype.SessionID(former),
			subject:   contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: subject},
		})
		return b, sub
	}
	t.Run("closes what moved onto a newer session already closed", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			reg := &supersessionRegistry{live: map[uint16]bool{former: true}, subjects: map[uint16]datatype.NodeID{former: subject, newer: subject}}
			b, sub := setup(t, reg)
			b.SessionSuperseded(datatype.SessionID(former), datatype.SessionID(newer))
			if !sub.IsClosed() {
				t.Fatalf("the subscription moved onto closed session %d lives on (on %d)", newer, sub.CurrentSessionID())
			}
		})
	})
	t.Run("moves onto a live newer session", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			reg := &supersessionRegistry{live: map[uint16]bool{former: true, newer: true}, subjects: map[uint16]datatype.NodeID{former: subject, newer: subject}}
			b, sub := setup(t, reg)
			b.SessionSuperseded(datatype.SessionID(former), datatype.SessionID(newer))
			if sub.IsClosed() || sub.CurrentSessionID() != datatype.SessionID(newer) {
				t.Fatalf("closed %v, on %d; want open on %d", sub.IsClosed(), sub.CurrentSessionID(), newer)
			}
		})
	})
	// A newer session the lookup still holds is judged, not waved through.
	// matter.js supersedes only with a CASE session of the same peer that
	// has equal CATs (supersedes,
	// packages/protocol/src/session/SessionManager.ts:1250-1258 at
	// 2fc8945be), so a held newer session that resolves to no fabric, to
	// node 0 or to PASE takes nothing.
	for _, tc := range []struct {
		name string
		reg  func() *supersessionRegistry
	}{
		{"moves nothing onto a held session without a fabric", func() *supersessionRegistry {
			return &supersessionRegistry{
				live: map[uint16]bool{former: true, newer: true}, subjects: map[uint16]datatype.NodeID{former: subject, newer: subject},
				fabrics: map[datatype.SessionID]uint8{datatype.SessionID(newer): 0},
			}
		}},
		{"moves nothing onto a held session of node 0", func() *supersessionRegistry {
			return &supersessionRegistry{live: map[uint16]bool{former: true, newer: true}, subjects: map[uint16]datatype.NodeID{former: subject, newer: 0}}
		}},
		{"moves nothing onto a held PASE session", func() *supersessionRegistry {
			return &supersessionRegistry{
				live: map[uint16]bool{former: true, newer: true}, subjects: map[uint16]datatype.NodeID{former: subject, newer: subject},
				pase: map[uint16]bool{newer: true},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, sub := setup(t, tc.reg())
				b.SessionSuperseded(datatype.SessionID(former), datatype.SessionID(newer))
				if sub.IsClosed() || sub.CurrentSessionID() != datatype.SessionID(former) {
					t.Fatalf("closed %v, on %d; want left open on %d", sub.IsClosed(), sub.CurrentSessionID(), former)
				}
			})
		})
	}
	t.Run("moves nothing onto a session of another subject", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			reg := &supersessionRegistry{live: map[uint16]bool{former: true, newer: true}, subjects: map[uint16]datatype.NodeID{former: subject, newer: 0xCCCC}}
			b, sub := setup(t, reg)
			b.SessionSuperseded(datatype.SessionID(former), datatype.SessionID(newer))
			if sub.IsClosed() || sub.CurrentSessionID() != datatype.SessionID(former) {
				t.Fatalf("closed %v, on %d; want left open on %d", sub.IsClosed(), sub.CurrentSessionID(), former)
			}
		})
	})
}
