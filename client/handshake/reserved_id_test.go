// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/route"
)

// countingTable is a node's session table that counts what is reserved.
type countingTable struct{ reserved, released int }

func (c *countingTable) Allocate(context.Context) (datatype.SessionID, error) {
	c.reserved++
	return datatype.SessionID(0x100 + c.reserved), nil
}
func (*countingTable) Hold(datatype.SessionID) error                    { return nil }
func (*countingTable) Established(*exchange.Session)                    {}
func (*countingTable) Closing(context.Context, *exchange.Session, bool) {}
func (c *countingTable) Release(datatype.SessionID)                     { c.released++ }

// deadConn is a socket whose every send fails.
type deadConn struct{}

func (deadConn) Send(*net.UDPAddr, []byte) error { return errors.New("test: network unreachable") }

// TestFailedHandshakeGivesItsSessionIDBack: a handshake that ends without a
// session returns the id it reserved in the node's session table, so
// connection attempts to a peer that is away leave nothing behind.
func TestFailedHandshakeGivesItsSessionIDBack(t *testing.T) {
	t.Parallel()
	_, fabric := commissionedFabricOffline(t)
	r := route.UDP(netip.MustParseAddrPort("[::1]:5540"))
	for name, run := range map[string]func(m *exchange.Manager) error{
		"PASE": func(m *exchange.Manager) error {
			_, err := handshake.PASE(t.Context(), m, r, testPasscode, handshake.PASEOptions{})
			return err
		},
		"CASE": func(m *exchange.Manager) error {
			_, _, err := handshake.CASE(t.Context(), m, r, fabric, testNodeID, handshake.CASEOptions{})
			return err
		},
	} {
		table := &countingTable{}
		m, err := exchange.NewManager(deadConn{}, exchange.Config{Version: versiontest.Profile(), Table: table})
		if err != nil {
			t.Fatal(err)
		}
		if err := run(m); err == nil {
			t.Errorf("a %s over a dead socket succeeded", name)
		}
		if table.reserved != 1 || table.released != 1 {
			t.Errorf("%s reserved %d ids and gave %d back, want one each", name, table.reserved, table.released)
		}
		_ = m.Close(context.Background())
	}
}
