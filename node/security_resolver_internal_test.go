// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

// The node's operational resolver (operationalResolver) driven through the
// bridge's port, bridge.OperationalResolver: one resolution of
// client/discovery on a cache of its own, over a scripted mDNS responder.

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// scriptedQueryConn answers every query it is sent through respond and
// records whether it was closed.
type scriptedQueryConn struct {
	mu      sync.Mutex
	queries []*dns.Msg
	closed  bool
	out     chan mdns.QueryResponse
	respond func(q *dns.Msg) [][]byte
}

func (c *scriptedQueryConn) Send(msg []byte) error {
	q := new(dns.Msg)
	if err := q.Unpack(msg); err != nil {
		return err
	}
	c.mu.Lock()
	c.queries = append(c.queries, q)
	c.mu.Unlock()
	for _, r := range c.respond(q) {
		c.out <- mdns.QueryResponse{Msg: r}
	}
	return nil
}

func (c *scriptedQueryConn) Responses() <-chan mdns.QueryResponse { return c.out }

func (c *scriptedQueryConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}

func (c *scriptedQueryConn) state() (queries []*dns.Msg, closed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*dns.Msg(nil), c.queries...), c.closed
}

// resolverOn is the node's resolver on conn.
func resolverOn(conn *scriptedQueryConn) bridge.OperationalResolver {
	return operationalResolver{
		logger: slog.New(slog.DiscardHandler),
		open: func(logger *slog.Logger) (*discovery.Names, error) {
			return discovery.NewNames(conn, logger), nil
		},
	}
}

func packAnswers(t *testing.T, rrs ...dns.RR) []byte {
	t.Helper()
	m := new(dns.Msg)
	m.Response, m.Authoritative = true, true
	m.Answer = rrs
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var (
	resolveCFID = [8]byte{0x87, 0xE1, 0xB0, 0x04, 0xE2, 0x35, 0xA1, 0x30}
	resolveNode = datatype.NodeID(0x8FC7772401CD0696)
)

// TestOperationalResolverResolvesThroughDiscovery: the port answers with
// the SRV target's addresses, most desirable first, and the resolution's
// cache is closed when it returns.
func TestOperationalResolverResolvesThroughDiscovery(t *testing.T) {
	t.Parallel()
	instance := mdns.OperationalInstanceQName(resolveCFID, resolveNode)
	hdr := func(name string, rrtype uint16) dns.RR_Header {
		return dns.RR_Header{Name: name, Rrtype: rrtype, Class: dns.ClassINET, Ttl: 120}
	}
	conn := &scriptedQueryConn{out: make(chan mdns.QueryResponse, 16), respond: func(q *dns.Msg) [][]byte {
		for _, question := range q.Question {
			if question.Qtype == dns.TypeSRV && strings.EqualFold(question.Name, instance) {
				return [][]byte{packAnswers(t,
					&dns.SRV{Hdr: hdr(instance, dns.TypeSRV), Target: "ctrl.local.", Port: 5540},
					&dns.A{Hdr: hdr("ctrl.local.", dns.TypeA), A: net.ParseIP("192.168.1.20")},
					&dns.AAAA{Hdr: hdr("ctrl.local.", dns.TypeAAAA), AAAA: net.ParseIP("fd00::20")},
				)}
			}
		}
		return nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	addrs, err := resolverOn(conn).ResolveOperational(ctx, resolveCFID, resolveNode)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(addrs))
	for i, a := range addrs {
		got[i] = a.String()
	}
	if want := "[fd00::20]:5540 192.168.1.20:5540"; strings.Join(got, " ") != want {
		t.Fatalf("addresses %v, want %s", got, want)
	}
	if queries, closed := conn.state(); len(queries) == 0 || !closed {
		t.Fatalf("%d queries, cache closed %v; want a query and a closed cache", len(queries), closed)
	}
}

// TestOperationalResolverEndsWithItsContext: a peer that never answers
// ends the resolution with the context's error, and its cache is closed.
func TestOperationalResolverEndsWithItsContext(t *testing.T) {
	t.Parallel()
	conn := &scriptedQueryConn{out: make(chan mdns.QueryResponse, 16), respond: func(*dns.Msg) [][]byte { return nil }}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := resolverOn(conn).ResolveOperational(ctx, resolveCFID, resolveNode)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the context's deadline", err)
	}
	if _, closed := conn.state(); !closed {
		t.Fatal("the resolution's cache was left open")
	}
}

// TestOperationalResolverOpenFailure: a cache that cannot be opened fails
// the resolution with the cause.
func TestOperationalResolverOpenFailure(t *testing.T) {
	t.Parallel()
	cause := errors.New("no multicast interface")
	r := operationalResolver{open: func(*slog.Logger) (*discovery.Names, error) { return nil, cause }}
	if _, err := r.ResolveOperational(t.Context(), resolveCFID, resolveNode); !errors.Is(err, cause) {
		t.Fatalf("err %v, want %v", err, cause)
	}
}
