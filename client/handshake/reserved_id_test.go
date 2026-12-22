// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/route"
)

// countingTable is a node's session table that counts what is reserved.
type countingTable struct{ reserved map[datatype.SessionID]int }

func (c *countingTable) Allocate(context.Context) (datatype.SessionID, error) {
	id := datatype.SessionID(0x100 + len(c.reserved))
	c.reserved[id]++
	return id, nil
}
func (*countingTable) Hold(datatype.SessionID) error                    { return nil }
func (*countingTable) Established(*exchange.Session)                    {}
func (*countingTable) Closing(context.Context, *exchange.Session, bool) {}
func (c *countingTable) Release(id datatype.SessionID)                  { c.reserved[id]-- }
func (c *countingTable) left() (n int) {
	for _, r := range c.reserved {
		n += r
	}
	return n
}

// deadConn is a socket whose every send fails.
type deadConn struct{}

func (deadConn) Send(*net.UDPAddr, []byte) error { return errors.New("test: network unreachable") }

// TestFailedHandshakeGivesItsSessionIDBack: a handshake that ends without a
// session returns the id it reserved in the node's session table, so
// connection attempts to a peer that is away leave nothing behind.
func TestFailedHandshakeGivesItsSessionIDBack(t *testing.T) {
	t.Parallel()
	table := &countingTable{reserved: map[datatype.SessionID]int{}}
	m, err := exchange.NewManager(deadConn{}, exchange.Config{Table: table})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close(context.Background()) }()
	r := route.UDP(netip.MustParseAddrPort("[::1]:5540"))
	if _, err := PASE(t.Context(), m, r, 20202021, PASEOptions{}); err == nil {
		t.Fatal("a PASE over a dead socket succeeded")
	}
	if len(table.reserved) != 1 || table.left() != 0 {
		t.Fatalf("PASE reserved %d ids and left %d", len(table.reserved), table.left())
	}

	id, err := reserveID(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = id.registered(nil, errors.New("test: not registered"))
	id.release()
	if table.left() != 0 {
		t.Fatal("an id no session took was kept")
	}
	id, err = reserveID(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = id.registered(nil, nil)
	id.release()
	if table.left() != 1 {
		t.Fatal("the end of the handshake took the id from its session")
	}
}
