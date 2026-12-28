// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/mdns"
)

// deadAddresses are addresses the device of a manyAddressConn announces and
// nobody answers at; each costs a PASE attempt before the next one starts.
var deadAddresses = []string{"fe80::dead:1", "fe80::dead:2", "fe80::dead:3", "fe80::dead:4"}

// manyAddressConn is a DNS-SD connection whose every query is answered with
// the device's services: the commissionable one at a host with the
// deadAddresses before the device's own, the operational ones at a host with
// that alone.
type manyAddressConn struct {
	dev atomic.Pointer[fabrictest.Device]
	out chan mdns.QueryResponse
	// onRequest leaves the device's own address out of every answer but
	// the one to a query for the host's addresses.
	onRequest bool
}

func (c *manyAddressConn) Responses() <-chan mdns.QueryResponse { return c.out }
func (c *manyAddressConn) Close() error                         { return nil }

func (c *manyAddressConn) Send(msg []byte) error {
	dev := c.dev.Load()
	query := new(dns.Msg)
	if err := query.Unpack(msg); err != nil || query.Response || dev == nil {
		return err
	}
	const own, many = "own.local.", "many.local."
	reply := &dns.Msg{MsgHdr: dns.MsgHdr{Response: true, Authoritative: true}}
	hdr := func(name string, typ uint16) dns.RR_Header {
		return dns.RR_Header{Name: name, Rrtype: typ, Class: dns.ClassINET, Ttl: 120}
	}
	services := fabrictestseam.DeviceOf(dev).Advertiser().Active()
	for i := range services {
		svc := &services[i]
		typeName, host := svc.ServiceType+".local.", own
		if svc.ServiceType == "_matterc._udp" {
			host = many
		}
		reply.Answer = append(reply.Answer, &dns.PTR{Hdr: hdr(typeName, dns.TypePTR), Ptr: svc.FQDN()})
		for _, sub := range svc.Subtypes {
			reply.Answer = append(reply.Answer, &dns.PTR{Hdr: hdr(sub+"._sub."+typeName, dns.TypePTR), Ptr: svc.FQDN()})
		}
		reply.Answer = append(reply.Answer,
			&dns.SRV{Hdr: hdr(svc.FQDN(), dns.TypeSRV), Target: host, Port: svc.Port},
			&dns.TXT{Hdr: hdr(svc.FQDN(), dns.TypeTXT), Txt: svc.MarshalTXT()})
	}
	for _, a := range deadAddresses {
		reply.Answer = append(reply.Answer, &dns.AAAA{Hdr: hdr(many, dns.TypeAAAA), AAAA: net.ParseIP(a)})
	}
	if !c.onRequest || slices.ContainsFunc(query.Question, func(q dns.Question) bool { return q.Name == many }) {
		reply.Answer = append(reply.Answer, &dns.AAAA{Hdr: hdr(many, dns.TypeAAAA), AAAA: dev.Addr().IP})
	}
	reply.Answer = append(reply.Answer, &dns.AAAA{Hdr: hdr(own, dns.TypeAAAA), AAAA: dev.Addr().IP})
	b, err := reply.Pack()
	if err != nil {
		return err
	}
	select {
	case c.out <- mdns.QueryResponse{Msg: b}:
	default:
	}
	return nil
}

// TestPairRaceReachesALateAddress: a device found by a search announces four
// addresses nobody answers at before its own. Each takes its time, more in
// all than commissioner.DefaultPASETimeout; the attempt has the search's
// bound for PASE, as in matter.js, and reaches the fifth. A PASETimeout the
// host sets still bounds the attempt, and a device at a known address keeps
// the commissioner's default.
func TestPairRaceReachesALateAddress(t *testing.T) {
	t.Parallel()
	conn := &manyAddressConn{out: make(chan mdns.QueryResponse, 64)}
	site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		cfg.Names = func(log *slog.Logger) (*discovery.Names, error) { return discovery.NewNames(conn, log), nil }
	})
	conn.dev.Store(dev)
	id := discovery.ByLongDiscriminator(dev.Discriminator())
	_, err := pairTarget(t, site, c, controller.ByPasscode(id, dev.Passcode()), controller.PairOptions{
		SearchTimeout: 2 * time.Minute, PASETimeout: 5 * time.Second, OnAttestationFailure: acceptTestAttestation,
	})
	var unreachable *commissioner.PeerCommunicationError
	if !errors.As(err, &unreachable) {
		t.Fatalf("with a PASETimeout of 5 s: %v, want a PeerCommunicationError", err)
	}

	start := site.Clock().Now()
	known := client.Device{D: dev.Discriminator()}
	for _, a := range deadAddresses {
		known.Addresses = append(known.Addresses, discovery.Address{IP: netip.MustParseAddr(a), Port: 5540})
	}
	known.Addresses = append(known.Addresses, discovery.Address{IP: dev.Addr().AddrPort().Addr(), Port: dev.Addr().AddrPort().Port()})
	_, err = pairTarget(t, site, c, controller.Discovered(known, dev.Passcode()), controller.PairOptions{OnAttestationFailure: acceptTestAttestation})
	if took := site.Clock().Now().Sub(start); !errors.As(err, &unreachable) || took < commissioner.DefaultPASETimeout || took > commissioner.DefaultPASETimeout+5*time.Second {
		t.Fatalf("a known device: %v after %v, want a PeerCommunicationError at the commissioner's default", err, took)
	}

	start = site.Clock().Now()
	n, err := pairTarget(t, site, c, controller.ByPasscode(id, dev.Passcode()), controller.PairOptions{OnAttestationFailure: acceptTestAttestation})
	took := site.Clock().Now().Sub(start)
	if err != nil || !n.IsCommissioned() {
		t.Fatalf("Pair after %v: %v", took, err)
	}
	if took <= commissioner.DefaultPASETimeout {
		t.Fatalf("paired after %v: the addresses before the device's own took no longer than the default budget", took)
	}
}

// TestPairTakesUpAnAddressLearnedDuringTheAttempt: the device is found with
// addresses nobody answers at, and its host names the device's own only when
// it is asked for its addresses, which the attempt does. That attempt
// commissions the device (go-fabric#888; by_design
// BD-Matter-Commissioner-LateAddresses).
func TestPairTakesUpAnAddressLearnedDuringTheAttempt(t *testing.T) {
	t.Parallel()
	conn := &manyAddressConn{out: make(chan mdns.QueryResponse, 64), onRequest: true}
	site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		cfg.Names = func(log *slog.Logger) (*discovery.Names, error) { return discovery.NewNames(conn, log), nil }
	})
	conn.dev.Store(dev)
	id := discovery.ByLongDiscriminator(dev.Discriminator())
	n, err := pairTarget(t, site, c, controller.ByPasscode(id, dev.Passcode()), controller.PairOptions{OnAttestationFailure: acceptTestAttestation})
	if err != nil || !n.IsCommissioned() {
		t.Fatalf("Pair: %v", err)
	}
}
