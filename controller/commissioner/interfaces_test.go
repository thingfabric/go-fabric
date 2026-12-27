// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/peer"
)

// TestEstablishPASEOnNamedInterfaces: a device's link-local address on
// another interface than the peer set is held to is not tried, and a device
// without another fails at once, with the address in the error.
func TestEstablishPASEOnNamedInterfaces(t *testing.T) {
	t.Parallel()
	_, addr := startNode(t, nil, "127.0.0.1:0")
	c := newController(t, discovery.NewNames(newFakeMDNS(), discard()), "127.0.0.1:0")
	held, err := peer.NewSet(peer.Context{Exchanges: c.mgr, Names: c.names, Fabrics: c.fabric.Lookup, Logger: discard(), Interfaces: []string{"held0"}})
	if err != nil {
		t.Fatal(err)
	}
	c.com.cfg.Peers = held
	foreign := &net.UDPAddr{IP: net.ParseIP("fe80::9"), Zone: "other0", Port: 5540}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, _, err = c.com.EstablishPASE(ctx, PASEOptions{Addresses: []*net.UDPAddr{foreign}, Passcode: nodePasscode})
	var pc *PeerCommunicationError
	if !errors.As(err, &pc) || !strings.Contains(err.Error(), foreign.String()) {
		t.Fatalf("PASE at %s alone: %v, want a PeerCommunicationError naming it", foreign, err)
	}
	s, _, err := c.com.EstablishPASE(ctx, PASEOptions{Addresses: []*net.UDPAddr{foreign, addr}, Passcode: nodePasscode})
	if err != nil {
		t.Fatalf("PASE with the device's address beside it: %v", err)
	}
	if got := s.Route().UDPAddr().String(); got != addr.String() {
		t.Errorf("the session is at %s, want %s", got, addr)
	}
}
