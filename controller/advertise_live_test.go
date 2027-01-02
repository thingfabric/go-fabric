// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// hasIPv4 reports whether ifi has an IPv4 address of a network.
func hasIPv4(ifi *net.Interface) bool {
	addrs, _ := ifi.Addrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
			return true
		}
	}
	return false
}

// startedNode is a started node without a fabric, which publishes as m says.
func startedNode(t *testing.T, m node.MDNS) *node.Node {
	t.Helper()
	n, err := node.New(context.Background(), node.Config{
		Surface:            surface.Policies{Version: surface.Matter16},
		Network:            node.Network{Listen: "127.0.0.1:0", PreferIPv4: true, MDNS: m},
		Commissioning:      node.Commissioning{Passcode: 20202021, Discriminator: 3840, PBKDFIterations: 1000, Salt: []byte("SPAKE2P Key Salt")},
		ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001},
		BasicInformation:   node.BasicInformation{NodeLabel: "beside a controller", SerialNumber: "ADV-1"},
		Store:              node.StorePath{Path: filepath.Join(t.TempDir(), "node.db")},
		Logger:             slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return n
}

// answeredPort asks the link for the SRV record of svc's instance and returns the
// port the answer names, 0 when none comes.
func answeredPort(t *testing.T, q mdns.QueryConn, svc mdns.Service) uint16 {
	t.Helper()
	name := svc.InstanceName + "." + svc.ServiceType + ".local."
	msg := new(dns.Msg)
	msg.SetQuestion(name, dns.TypeSRV)
	msg.Id, msg.RecursionDesired = 0, false
	out, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if err := q.Send(out); err != nil {
			t.Skipf("the host sends no multicast: %v", err)
		}
		if port := awaitPort(t, q, name); port != 0 {
			return port
		}
	}
	return 0
}

// awaitPort is the port the next answer for name gives, 0 when none comes within a
// second.
func awaitPort(t *testing.T, q mdns.QueryConn, name string) uint16 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for {
		select {
		case r := <-q.Responses():
			m := new(dns.Msg)
			if m.Unpack(r.Msg) != nil {
				continue
			}
			for _, rr := range m.Answer {
				if srv, ok := rr.(*dns.SRV); ok && strings.EqualFold(srv.Hdr.Name, name) && srv.Hdr.Ttl > 0 {
					return srv.Port
				}
			}
		case <-ctx.Done():
			return 0
		}
	}
}

// TestNodeAndControllerAnswerSideBySide: a node and a controller in one process,
// neither given an advertiser, each open a responder on the mDNS port, and each
// answers for its own record; the controller goes on when the node has stopped.
// On real sockets, held to one interface.
func TestNodeAndControllerAnswerSideBySide(t *testing.T) {
	if testing.Short() {
		t.Skip("live multicast test: skipped under -short")
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Skip(err)
	}
	for _, ifi := range ifaces {
		const need = net.FlagUp | net.FlagMulticast
		if ifi.Flags&need != need || ifi.Flags&net.FlagLoopback != 0 || mdns.DefaultInterfaceFilter(ifi.Name) || !hasIPv4(&ifi) {
			continue
		}
		cfg := config(openDB(t))
		cfg.Advertiser, cfg.Interfaces = nil, []string{ifi.Name}
		c, err := controller.New(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		n := startedNode(t, node.MDNSResponder{Interfaces: []string{ifi.Name}})
		q, err := mdns.OpenQueryConnOn([]string{ifi.Name}, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Skip(err)
		}
		t.Cleanup(func() { _ = q.Close() })
		own := controller.PublishedRecords(c)
		if len(own) != 1 || len(n.MDNSServices()) == 0 {
			t.Skipf("no record published on %s", ifi.Name)
		}
		nodes := n.MDNSServices()[0]
		got, gotNode := answeredPort(t, q, own[0]), answeredPort(t, q, nodes)
		if got == 0 && gotNode == 0 {
			t.Skipf("%s loops no multicast back", ifi.Name)
		}
		if int(got) != c.Addr().Port || gotNode != nodes.Port {
			t.Fatalf("on %s the controller is answered for with port %d, want %d, the node with %d, want %d", ifi.Name, got, c.Addr().Port, gotNode, nodes.Port)
		}
		if err := n.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := answeredPort(t, q, own[0]); int(got) != c.Addr().Port {
			t.Errorf("after the node stopped the controller is answered for with port %d, want %d", got, c.Addr().Port)
		}
		return
	}
	t.Skip("no interface with multicast is up")
}

// TestNodeTakesASharedAdvertiserWithIt: what [controller.Config].Advertiser warns
// of. One advertiser given to both loses the controller's record when the node
// stops.
func TestNodeTakesASharedAdvertiserWithIt(t *testing.T) {
	t.Parallel()
	adv := mdns.NewNoop()
	cfg := config(openDB(t))
	cfg.Advertiser = adv
	c, err := controller.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(context.Background()) }()
	n := startedNode(t, node.MDNSAdvertiser{Advertiser: adv})
	if got := len(adv.Active()); got != 2 {
		t.Fatalf("%d records beside each other, want the controller's and the node's", got)
	}
	if err := n.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := adv.Active(); len(got) != 0 {
		t.Errorf("%d records after the node stopped: the shared advertiser kept the controller's, so its documentation is out of date", len(got))
	}
}
