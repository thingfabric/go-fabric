// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command stack writes a controller's database with v0.4.0, which has no
// controller facade: it builds the stack its reference controller builds — the
// CA on the settings, the fabric, the commissioner, the registry on the SQL
// store — and commissions two nodes of the release over loopback UDP.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/controller/discovery"
	"thingfabric.dev/go-fabric/controller/exchange"
	"thingfabric.dev/go-fabric/controller/interaction"
	"thingfabric.dev/go-fabric/controller/peer"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/udp"
)

const passcode = 20202021

// The controller's fabric and the node ids it gives.
const (
	fabricID   = 0xF1F1
	rootNodeID = 0xC0DE
)

var nodeIDs = [2]uint64{0x1001, 0x1002}

func openDB(path string) *sql.DB {
	return must1(sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"))
}

func openStores(_ context.Context, db *sql.DB) (*store.Store, *sqlstore.Store) {
	return store.New(db), sqlstore.New(db)
}

// names answers the operational lookups with the nodes' loopback addresses.
type names struct {
	out  chan mdns.QueryResponse
	stop sync.Once
}

func (*names) Send([]byte) error                      { return nil }
func (n *names) Responses() <-chan mdns.QueryResponse { return n.out }
func (n *names) Close() error                         { return nil }

func (n *names) publish(compressed [8]byte, nodeID uint64, addr netip.AddrPort) {
	hdr := func(name string, typ uint16) dns.RR_Header {
		return dns.RR_Header{Name: dns.Fqdn(name), Rrtype: typ, Class: dns.ClassINET | 0x8000, Ttl: 120}
	}
	op, host := discovery.OperationalQName(compressed, nodeID), fmt.Sprintf("fixture-%d.local", nodeID)
	msg := new(dns.Msg)
	msg.Response = true
	msg.Answer = []dns.RR{
		&dns.SRV{Hdr: hdr(op, dns.TypeSRV), Target: host + ".", Port: addr.Port()},
		&dns.TXT{Hdr: hdr(op, dns.TypeTXT), Txt: []string{"SII=500", "SAI=300"}},
		&dns.A{Hdr: hdr(host, dns.TypeA), A: net.IP(addr.Addr().AsSlice())},
	}
	n.out <- mdns.QueryResponse{Msg: must1(msg.Pack())}
}

func startNode(ctx context.Context, i int, label string) *node.Node {
	db := must1(sql.Open("sqlite", "file:"+outPath(fmt.Sprintf("device%d.db", i))+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"))
	n := must1(node.New(node.Config{
		Network:            node.Network{Listen: "127.0.0.1:0", PreferIPv4: true},
		Commissioning:      node.Commissioning{Passcode: passcode, Discriminator: 3840, PBKDFIterations: 1000, Salt: []byte("SPAKE2P Key Salt")},
		ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001},
		BasicInformation: node.BasicInformation{
			VendorName: "Fixture vendor", ProductName: "Fixture product", NodeLabel: label, SerialNumber: fmt.Sprintf("FIXTURE-%d", i+1),
			HardwareVersion: 1, HardwareVersionString: "1", SoftwareVersion: 1, SoftwareVersionString: "1",
		},
		Store: node.Store{DB: db}, Advertiser: mdns.NewNoop(), Logger: slog.New(slog.DiscardHandler),
	}))
	key := fmt.Sprintf("lamp:%d", i+1)
	must(n.Aggregator().Add(ctx, must1(device.NewOnOffLight(device.Options{StableKey: endpoint.StringKey(key), Name: key}))))
	must(n.Start(ctx))
	return n
}

func main() {
	log.SetFlags(log.Lshortfile)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	quiet := slog.New(slog.DiscardHandler)
	path := outPath("controller.db")
	exp := controllerExpectation{Origin: originOf(), Counters: map[string]uint64{}, LeftOut: []string{"ICD registration, onboarding codes, group keys: the release's controller keeps none"}}
	sec := controllerSecrets{Images: map[string][]storedCluster{}}

	db := openDB(path)
	must(store.Apply(ctx, db))
	must(sqlstore.Apply(ctx, db))
	keep := ca.SettingStore{Settings: store.New(db)}
	authority := must1(ca.New(ca.Config{Store: keep, IntermediateCA: variant() == "intermediate"}))
	fabric := must1(commissioner.NewFabric(authority, commissioner.FabricConfig{FabricID: fabricID, RootNodeID: rootNodeID, VendorID: 0xFFF1, Label: "Fixture controller", Store: keep}))

	listener := must1(udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true}))
	exchanges := must1(exchange.NewManager(listener, exchange.Config{Logger: quiet}))
	serve, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = listener.Serve(serve, exchanges.HandleDatagram)
	}()
	dnssd := &names{out: make(chan mdns.QueryResponse, 8)}
	cache := discovery.NewNames(dnssd, quiet)
	resumption := &peer.MemoryResumptionStore{}
	peers := must1(peer.NewSet(peer.Context{Exchanges: exchanges, Names: cache, Fabrics: fabric.Lookup, Resumption: resumption, Logger: quiet}))
	subs := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Logger: quiet})
	com := must1(commissioner.New(commissioner.Context{
		Exchanges: exchanges, Peers: peers, Attestation: attestation.TestStore(), Logger: quiet,
		Subscriptions: subs, Fabrics: []*commissioner.Fabric{fabric}, Resumption: resumption,
	}))
	registry := must1(client.NewRegistry(client.RegistryConfig{
		Store: sqlstore.New(db), Commissioner: com, Peers: peers, Exchanges: exchanges, Fabrics: []*commissioner.Fabric{fabric},
		Subscriptions: subs, AutoStart: true, Logger: quiet, Node: client.Config{Logger: quiet},
	}))
	must(registry.Start(ctx))

	var paired []*client.Node
	var devices []*node.Node
	for i, label := range []string{"Fixture hall", "Fixture cellar"} {
		dev := startNode(ctx, i, label)
		devices = append(devices, dev)
		addr := netip.MustParseAddrPort(dev.Bridge().LocalAddr())
		dnssd.publish(fabric.Identity.CompressedFabricID, nodeIDs[i], addr)
		n := must1(registry.ForDevice(ctx, discovery.Device{InstanceID: label, Addresses: []discovery.Address{{IP: addr.Addr(), Port: addr.Port()}}}))
		must(registry.Commission(ctx, n, client.CommissionOptions{Options: commissioner.Options{Passcode: passcode, NodeID: nodeIDs[i], OnAttestationFailure: attestation.Accept()}}))
		for !n.SubscriptionActive() {
			must(ctx.Err())
			time.Sleep(20 * time.Millisecond)
		}
		light := uint16(0)
		for _, ep := range dev.Bridge().Topology().Bridged() {
			if ep.SourceKey != nil && strings.HasPrefix(ep.SourceKey.String(), "lamp:") {
				light = ep.ID
			}
		}
		paired = append(paired, n)
		exp.Nodes = append(exp.Nodes, controlledNode{ID: n.ID(), NodeID: nodeIDs[i], Disabled: i == 1, NodeLabel: label, SerialNumber: fmt.Sprintf("FIXTURE-%d", i+1), Light: light})
	}
	must(paired[1].Disable(ctx))
	if !paired[1].Disabled() {
		log.Fatal("the node is not disabled")
	}
	must(registry.Close(ctx))
	must(subs.Close(ctx))
	com.Close()
	peers.Close(ctx)
	exchanges.Close()
	stop()
	<-served
	must(cache.Close())
	must(db.Close())
	for _, dev := range devices {
		must(dev.Stop(ctx))
	}
	collect(path, &exp, &sec)
	writeJSON("expect.json", exp)
	writeJSON("keys.json", sec)
	os.Exit(0)
}
