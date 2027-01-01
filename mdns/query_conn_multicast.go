// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"cmp"
	"context"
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

// multicastQueryConn is the production [QueryConn]: the mDNS groups on every
// multicast interface, or on the ones a host names, UDP/5353, shared with the
// advertiser. It runs on the responder's sockets, which name the interface of
// each datagram in both directions. A message goes out on each interface. Every
// message sent, and a check each minute, lists the interfaces and joins the
// groups on what came up since; the check also opens the sockets again when one
// of them stopped receiving.
type multicastQueryConn struct {
	// names are the interfaces it is held to; none is every one.
	names []string
	log   *slog.Logger
	clk   clockvar.Var
	watch *netwatch.Watcher
	out   chan QueryResponse
	// open binds fresh sockets joined to the groups on ifaces.
	open func(ifaces []net.Interface) (*sockets, error)
	// used are the named interfaces that are up, by index: what a received
	// message is judged by.
	used atomic.Pointer[map[int]bool]

	// mu guards what follows.
	mu     sync.Mutex
	wire   *sockets
	closed bool
	// inUse is what the log said last.
	inUse string
}

func openMulticastQueryConn(names []string, logger *slog.Logger) (QueryConn, error) {
	if err := netiface.Check(names); err != nil {
		return nil, fmt.Errorf("mdns: %w", err)
	}
	c := newMulticastQueryConn(names, logger)
	wire, err := c.open(netiface.Select(c.names, listMulticastInterfaces()))
	if err != nil {
		return nil, err
	}
	c.wire = wire
	c.watch.Start() // describe lists the interfaces for the first time
	return c, nil
}

// newMulticastQueryConn is the connection without its sockets open.
func newMulticastQueryConn(names []string, logger *slog.Logger) *multicastQueryConn {
	c := &multicastQueryConn{names: slices.Clone(names), log: cmp.Or(logger, slog.Default()), out: make(chan QueryResponse, 16)}
	c.wire = c.newSockets()
	c.open = func(ifaces []net.Interface) (*sockets, error) {
		s := c.newSockets()
		if err := s.open(ifaces); err != nil {
			return nil, err
		}
		return s, nil
	}
	c.watch = netwatch.New(c.clk.Load, c.describe, func([]string) {})
	return c
}

// newSockets are sockets for c, not open. Their other log lines speak of a
// responder; links says which interfaces are in use.
func (c *multicastQueryConn) newSockets() *sockets {
	return &sockets{log: slog.New(slog.DiscardHandler), querier: c.log, clk: &c.clk, interfaces: c.names, handle: c.receive}
}

// sockets are the ones in use.
func (c *multicastQueryConn) sockets() *sockets {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wire
}

// links lists the interfaces that are up and joins the groups on those that
// came up since. Of a connection that is held to no name the loopback interface
// is one only while there is no other: what this host sends on a network it
// hears there.
func (c *multicastQueryConn) links() []link {
	ls := c.sockets().links()
	if len(c.names) == 0 && slices.ContainsFunc(ls, func(l link) bool { return !l.loopback }) {
		ls = slices.DeleteFunc(ls, func(l link) bool { return l.loopback })
	}
	used, names := make(map[int]bool, len(ls)), make([]string, 0, len(ls))
	for _, l := range ls {
		used[l.index] = true
		names = append(names, l.name)
	}
	c.used.Store(&used)
	inUse := strings.Join(names, ",")
	c.mu.Lock()
	was := c.inUse
	c.inUse = inUse
	c.mu.Unlock()
	if was != inUse {
		// Without names every virtual interface of the host that comes or goes
		// is a change; the first and the last interface are news all the same.
		level := slog.LevelDebug
		if len(c.names) > 0 || was == "" || inUse == "" {
			level = slog.LevelInfo
		}
		c.log.Log(context.Background(), level, "mdns.querier.interfaces", slog.Any("interfaces", c.names), slog.Any("up", names))
	}
	return ls
}

// describe is the interface check's snapshot. Taking it is what the check is
// for here: it joins what came up, on sockets that receive.
func (c *multicastQueryConn) describe() map[string]string {
	c.reopen()
	out := map[string]string{}
	for _, l := range c.links() {
		out[l.name] = ""
	}
	return out
}

// reopen replaces the sockets when a receive loop of theirs gave up: nothing
// comes in over that address family any more. Sockets that cannot be opened
// leave the old ones in place, until the next check.
func (c *multicastQueryConn) reopen() {
	old := c.sockets()
	why := old.err()
	if why == nil {
		return
	}
	fresh, err := c.open(netiface.Select(c.names, listMulticastInterfaces()))
	if err != nil {
		c.log.Warn("mdns.querier.reopen_failed", slog.Any("stopped", why), slog.Any("err", err))
		return
	}
	c.mu.Lock()
	closed := c.closed
	if !closed {
		c.wire = fresh
	}
	c.mu.Unlock()
	if closed {
		_ = fresh.close()
		return
	}
	_ = old.close()
	c.log.Info("mdns.querier.reopened", slog.Any("stopped", why))
}

// receive takes a message; one of a connection held to named interfaces only
// when it arrived on one of them.
func (c *multicastQueryConn) receive(buf []byte, ifIndex int, _ *net.UDPAddr) {
	if len(c.names) > 0 {
		if used := c.used.Load(); used == nil || !(*used)[ifIndex] {
			return
		}
	}
	// A full queue drops the message; the next retry asks again.
	select {
	case c.out <- QueryResponse{Msg: slices.Clone(buf), IfIndex: ifIndex}:
	default:
	}
}

// Send multicasts msg on each interface that is up.
func (c *multicastQueryConn) Send(msg []byte) error {
	if err := c.sockets().deaf(); err != nil {
		return err
	}
	links := c.links()
	errs := make([]error, 0, len(links))
	sent := false
	for _, l := range links {
		reach, err := c.sockets().multicast(msg, l)
		sent = sent || (reach != ReachNone && reach != ReachFailed)
		errs = append(errs, err)
	}
	if sent {
		return nil
	}
	which := "no multicast interface"
	if len(c.names) > 0 {
		which = "none of the interfaces " + strings.Join(c.names, ", ")
	}
	return cmp.Or(errors.Join(errs...), fmt.Errorf("mdns: %s is up with an address", which))
}

func (c *multicastQueryConn) Responses() <-chan QueryResponse { return c.out }

func (c *multicastQueryConn) Close() error {
	c.watch.Stop()
	c.mu.Lock()
	c.closed = true
	wire := c.wire
	c.mu.Unlock()
	return wire.close()
}
