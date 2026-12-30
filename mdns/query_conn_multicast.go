// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"cmp"
	"fmt"
	"log/slog"
	"net"
	"slices"

	"thingfabric.dev/go-fabric/internal/clockvar"
)

// multicastQueryConn is the production [QueryConn]: the mDNS groups on
// every multicast interface, UDP/5353, shared with the advertiser. It runs on
// the responder's sockets, which outlive a failed read.
type multicastQueryConn struct {
	wire *sockets
	clk  clockvar.Var
	out  chan QueryResponse
}

func openMulticastQueryConn(logger *slog.Logger) (QueryConn, error) {
	c := newMulticastQueryConn(logger)
	var err4, err6 error
	c.wire.pc4, err4 = joinMcast4()
	c.wire.pc6, err6 = joinMcast6()
	if err4 != nil && err6 != nil {
		return nil, fmt.Errorf("join mDNS groups: %w / %w", err4, err6)
	}
	c.wire.start()
	return c, nil
}

// newMulticastQueryConn is the connection without its sockets open.
func newMulticastQueryConn(logger *slog.Logger) *multicastQueryConn {
	c := &multicastQueryConn{out: make(chan QueryResponse, 16)}
	c.wire = &sockets{log: slog.New(slog.DiscardHandler), querier: cmp.Or(logger, slog.Default()), clk: &c.clk, handle: c.receive}
	return c
}

func (c *multicastQueryConn) receive(buf []byte, ifIndex int, _ *net.UDPAddr) {
	offer(c.out, buf, ifIndex)
}

// offer puts a copy of a message into out. A full queue drops it; the next retry
// asks again.
func offer(out chan<- QueryResponse, buf []byte, ifIndex int) {
	select {
	case out <- QueryResponse{Msg: slices.Clone(buf), IfIndex: ifIndex}:
	default:
	}
}

func (c *multicastQueryConn) Send(msg []byte) error {
	if err := c.wire.deaf(); err != nil {
		return err
	}
	return c.wire.multicastByDefault(msg)
}

func (c *multicastQueryConn) Responses() <-chan QueryResponse { return c.out }

func (c *multicastQueryConn) Close() error {
	_ = c.wire.close()
	return nil
}
