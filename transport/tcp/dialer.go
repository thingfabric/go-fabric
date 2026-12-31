// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package tcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
)

// Dialer opens outgoing Matter TCP connections — the client role of
// matter.js TcpTransport (TcpTransport.ts:149-182 openChannel /
// #connect). The connection uses the same framing and handler contract
// as an inbound one — the bounded write of [Conn.Send] included — but
// measures no traffic: only a [Listener] reads a connection's idleness,
// to choose one to reclaim at its bound, and a dialled connection is no
// listener's. The zero value is usable.
type Dialer struct {
	// MaxPayloadSize is the largest message a connection sends or
	// receives, the length prefix not counted (TcpChannel.ts:37-41 at
	// 2fc8945be). Zero means [DefaultMaxPayloadSize].
	MaxPayloadSize int
	// Logger receives the connections' log lines. nil means
	// slog.Default.
	Logger *slog.Logger

	recoveredPanics panicCounter
}

// OnPanicRecovered sets fn to run once per handler or reader panic a
// connection of the dialer recovers, after it is logged; nil removes it. Safe while
// connections serve; fn runs on the connection's reader goroutine.
func (d *Dialer) OnPanicRecovered(fn func()) { d.recoveredPanics.set(fn) }

// Dial connects to addr ("host:port"; IPv6 first, as net.Dialer
// resolves) and starts reading it, handing every message to handler.
// Close the returned connection when done, and [Conn.Wait] for its
// reader and handler calls: the caller owns them.
func (d *Dialer) Dial(ctx context.Context, addr string, handler Handler) (*Conn, error) {
	if handler == nil {
		return nil, errors.New("tcp: nil handler")
	}
	var nd net.Dialer
	nc, err := nd.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tcp: dial %s: %w", addr, err)
	}
	// An abort that fired while the connect completed must not leave
	// an orphaned connection (TcpTransport.ts:174-180).
	if err := ctx.Err(); err != nil {
		_ = nc.Close()
		return nil, fmt.Errorf("tcp: dial %s: %w", addr, err)
	}
	c := newConn(nc, d.MaxPayloadSize, false, d.Logger, &d.recoveredPanics)
	go c.serve(handler) //nolint:contextcheck // the reader outlives the dial, and its log lines carry no request
	return c, nil
}
