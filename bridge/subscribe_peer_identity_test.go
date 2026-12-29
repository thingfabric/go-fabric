// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"bytes"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// identityTestLookup resolves CASE sessions with a fabric and a subject.
type identityTestLookup struct {
	*OperationalSessionLookup // nil: knows no session

	sess    map[datatype.SessionID]*channel.Session
	fabric  map[datatype.SessionID]uint8
	subject map[datatype.SessionID]uint64
}

func (l identityTestLookup) Lookup(id datatype.SessionID) (*channel.Session, bool) {
	s, ok := l.sess[id]
	return s, ok
}

func (l identityTestLookup) DescriptorFor(id datatype.SessionID) (SessionDescriptor, bool) {
	f, ok := l.fabric[id]
	return SessionDescriptor{
		AuthMode:    datatype.AuthModeCASE,
		Fabric:      datatype.FabricIndex(f),
		PeerNodeID:  datatype.NodeID(l.subject[id]),
		LocalNodeID: localNodeOf(l, id),
	}, ok
}

// identityTestPair is a CASE session pair between the bridge and peer.
func identityTestPair(t *testing.T, bridgeNode, peerNode uint64, k1, k2 byte) (bridgeSide, peerSide *channel.Session) {
	t.Helper()
	bk, pk := bytes.Repeat([]byte{k1}, 16), bytes.Repeat([]byte{k2}, 16)
	bs, err := channel.New(channel.Config{EncryptKey: bk, DecryptKey: pk, LocalNodeID: datatype.NodeID(bridgeNode), PeerNodeID: datatype.NodeID(peerNode), InitialCounter: 100})
	if err != nil {
		t.Fatal(err)
	}
	ps, err := channel.New(channel.Config{EncryptKey: pk, DecryptKey: bk, LocalNodeID: datatype.NodeID(peerNode), PeerNodeID: datatype.NodeID(bridgeNode), InitialCounter: 200})
	if err != nil {
		t.Fatal(err)
	}
	return bs, ps
}

// TestSubscribeAttributesToTheSessionPeerNotTheHeader: a SubscribeRequest
// with KeepSubscriptions=false on session A whose message header claims
// session B's peer as its source node id tears down A's subscriptions
// only. The header's source node id is chosen by the sender and not bound
// to the session; matter.js matches on the session's peer address
// (InteractionServer.ts:657, :661 at 2fc8945be).
func TestSubscribeAttributesToTheSessionPeerNotTheHeader(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const (
			bridgeNode, nodeA, nodeB uint64 = 0x1111, 0xAAAA, 0xBBBB
			sessA, sessB             uint16 = 10, 11
		)
		b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
		bA, pA := identityTestPair(t, bridgeNode, nodeA, 0x10, 0x20)
		bB, _ := identityTestPair(t, bridgeNode, nodeB, 0x30, 0x40)
		b.AttachSessionLookup(identityTestLookup{
			sess:    map[datatype.SessionID]*channel.Session{datatype.SessionID(sessA): bA, datatype.SessionID(sessB): bB},
			fabric:  map[datatype.SessionID]uint8{datatype.SessionID(sessA): 1, datatype.SessionID(sessB): 1},
			subject: map[datatype.SessionID]uint64{datatype.SessionID(sessA): nodeA, datatype.SessionID(sessB): nodeB},
		})
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(mgr)
		path := []im.ConcreteAttributePath{{HasEndpoint: true, Endpoint: 0, HasCluster: true, Cluster: 0x001D, HasAttribute: true, Attribute: 0}}
		victim, err := mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: datatype.NodeID(nodeB), SessionID: datatype.SessionID(sessB), MaxIntervalCeiling: 60, AttributePaths: path})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { b.SessionClosed(datatype.SessionID(sessA)) }) // ends the attacker's priming wait

		conn, _ := newSubscribeTestPeer(t, nw)
		bridgeAddr, err := net.ResolveUDPAddr("udp4", b.LocalAddr())
		if err != nil {
			t.Fatal(err)
		}
		enc := tlv.NewEncoder()
		im.SubscribeRequest{KeepSubscriptions: false, MaxIntervalCeiling: 60, AttributeRequests: path}.MarshalTLV(enc, versiontest.IM())
		payload, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 77, Initiator: true, NeedsAck: true}
		hdr := message.Header{SessionID: datatype.SessionID(sessA), HasSourceNodeID: true, SourceNodeID: nodeB}
		sealed, err := pA.Encrypt(&hdr, append(headerBytes(proto), payload...))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.WriteToUDP(append(headerBytes(hdr), sealed...), bridgeAddr); err != nil {
			t.Fatal(err)
		}
		// The teardown runs before the priming report: the attacker's first
		// reply means it is done.
		if _, _, ok := readOneIMDatagramFrom(t, conn, bridgeAddr, pA, 3*time.Second); !ok {
			t.Fatal("no reply to the SubscribeRequest reached session A's peer")
		}
		if _, err := mgr.Get(victim.ID); err != nil {
			t.Fatalf("session B's subscription is gone after a request on session A named B's node id in its header: %v", err)
		}
		for _, in := range mgr.Snapshot() {
			if in.SessionID == datatype.SessionID(sessA) && in.PeerNodeID != datatype.NodeID(nodeA) {
				t.Errorf("session A's subscription %d is recorded under peer %#x, want the session's peer %#x", in.ID, in.PeerNodeID, nodeA)
			}
		}
	})
}
