// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// activityRegistry orders a peer's sessions as the operational manager's
// NewestSessionForPeer does: newest peer activity first.
type activityRegistry struct {
	registryDefaults
	newestFirst []uint16
}

func (activityRegistry) Close(datatype.SessionID) error { return nil }
func (activityRegistry) CloseAllGraceful(time.Time) int { return 0 }
func (r activityRegistry) NewestSessionForPeer(_ datatype.FabricIndex, _ datatype.NodeID, usable func(datatype.SessionID) bool) (datatype.SessionID, bool) {
	for _, id := range r.newestFirst {
		if usable(datatype.SessionID(id)) {
			return datatype.SessionID(id), true
		}
	}
	return 0, false
}

// TestPeerSessionAddressIsTheNewestSessions: when the peer holds several
// sessions, the Check-In address is the UDP address of the session it was
// active on last, whatever the order of the address table; a newer session
// without a UDP address (a TCP route) hides no older UDP one.
func TestPeerSessionAddressIsTheNewestSessions(t *testing.T) {
	t.Parallel()
	const node = 0x1122_3344
	newest := &net.UDPAddr{IP: net.IPv6loopback, Port: 6000}
	for range 8 {
		table := sessionTable{}
		b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
		order := []uint16{40} // newest: a TCP route
		table[40] = tableSession{1, node}
		b.routes.storePeer(datatype.SessionID(40), routeOf(&net.TCPAddr{IP: net.IPv6loopback, Port: 5540}))
		order = append(order, 41)
		table[41] = tableSession{1, node}
		b.routes.storePeer(datatype.SessionID(41), routeOf(newest))
		for id := uint16(20); id < 36; id++ { // older sessions, addresses the peer left
			table[datatype.SessionID(id)] = tableSession{1, node}
			b.routes.storePeer(datatype.SessionID(id), routeOf(&net.UDPAddr{IP: net.IPv6loopback, Port: 7000 + int(id)}))
			order = append(order, id)
		}
		b.sessions = table
		b.sessionRegistry = activityRegistry{newestFirst: order}
		if got := b.PeerSessionAddress(1, node); got != newest {
			t.Fatalf("Check-In address %v, want the newest session's %v", got, newest)
		}
	}
}
