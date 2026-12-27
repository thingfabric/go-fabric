// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/internal/clockvar"
	"thingfabric.dev/go-fabric/internal/netiface"
	"thingfabric.dev/go-fabric/internal/netwatch"
)

// namedQueryConn is the [QueryConn] held to named interfaces
// ([OpenQueryConnOn]). It runs on the responder's sockets, which name the
// interface of each datagram in both directions and join an interface that
// comes up later.
type namedQueryConn struct {
	names []string
	log   *slog.Logger
	wire  *sockets
	clk   clockvar.Var
	watch *netwatch.Watcher
	out   chan QueryResponse
	// used are the named interfaces that are up, by index: what a received
	// message is judged by.
	used atomic.Pointer[map[int]bool]

	// mu guards inUse and stopped, what the log said last.
	mu      sync.Mutex
	inUse   string
	stopped bool
}

func openNamedQueryConn(names []string, logger *slog.Logger) (QueryConn, error) {
	if err := netiface.Check(names); err != nil {
		return nil, fmt.Errorf("mdns: %w", err)
	}
	c := newNamedQueryConn(names, logger)
	if err := c.wire.open(netiface.Select(c.names, listMulticastInterfaces())); err != nil {
		return nil, err
	}
	c.watch.Start() // describe lists the interfaces for the first time
	return c, nil
}

// newNamedQueryConn is the connection without its sockets open.
func newNamedQueryConn(names []string, logger *slog.Logger) *namedQueryConn {
	c := &namedQueryConn{names: slices.Clone(names), log: cmp.Or(logger, slog.Default()), out: make(chan QueryResponse, 16)}
	// The sockets' own log lines speak of a responder; links says what
	// concerns a querier.
	c.wire = &sockets{log: slog.New(slog.DiscardHandler), clk: &c.clk, interfaces: c.names, handle: c.receive}
	c.watch = netwatch.New(c.clk.Load, c.describe, func([]string) {})
	return c
}

// links lists the named interfaces that are up and joins the groups on those
// that came up since.
func (c *namedQueryConn) links() []link {
	ls := c.wire.links()
	used, names := make(map[int]bool, len(ls)), make([]string, 0, len(ls))
	for _, l := range ls {
		used[l.index] = true
		names = append(names, l.name)
	}
	c.used.Store(&used)
	inUse := strings.Join(names, ",")
	c.mu.Lock()
	changed := c.inUse != inUse
	c.inUse = inUse
	err := c.wire.err()
	stopped := err != nil && !c.stopped
	c.stopped = c.stopped || stopped
	c.mu.Unlock()
	if changed {
		c.log.Info("mdns.querier.interfaces", slog.Any("interfaces", c.names), slog.Any("up", names))
	}
	if stopped {
		c.log.Error("mdns.querier.receive_stopped", slog.Any("err", err))
	}
	return ls
}

// describe is the interface check's snapshot. Taking it is what the check is
// for here: it joins what came up.
func (c *namedQueryConn) describe() map[string]string {
	out := map[string]string{}
	for _, l := range c.links() {
		out[l.name] = ""
	}
	return out
}

// receive takes a message that arrived on one of the interfaces.
func (c *namedQueryConn) receive(buf []byte, ifIndex int, _ *net.UDPAddr) {
	if used := c.used.Load(); used == nil || !(*used)[ifIndex] {
		return
	}
	select {
	case c.out <- QueryResponse{Msg: slices.Clone(buf), IfIndex: ifIndex}:
	default: // a full queue drops; the next retry asks again
	}
}

// Send multicasts msg on each named interface that is up.
func (c *namedQueryConn) Send(msg []byte) error {
	links := c.links()
	errs := make([]error, 0, len(links))
	sent := false
	for _, l := range links {
		reach, err := c.wire.multicast(msg, l)
		sent = sent || (reach != ReachNone && reach != ReachFailed)
		errs = append(errs, err)
	}
	if sent {
		return nil
	}
	return cmp.Or(errors.Join(errs...), fmt.Errorf("mdns: none of the interfaces %s is up with an address", strings.Join(c.names, ", ")))
}

func (c *namedQueryConn) Responses() <-chan QueryResponse { return c.out }

func (c *namedQueryConn) Close() error {
	c.watch.Stop()
	return c.wire.close()
}
