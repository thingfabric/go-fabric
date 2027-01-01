// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"cmp"
	"database/sql"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"strconv"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/storeimage"
	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/udp"
)

// ControllerConfig is a controller.Config wired to the site, for a
// program's own controller.New to run on it: a host index with its UDP
// socket on the site's network (Listener) — on a loopback site the
// address New binds itself (Listen [::1]:0), so that with incoming TCP it
// picks a port free for both, as a program's controller does — the
// DNS-SD browser on the
// site's answers (Names), the site's clock carrying the host's in-flight
// counters (Clock), the site's logger, and a SQLite database of its own in
// the site's directory (DB, closed with the site). opts gives the vendor
// id, the label, the logger, the trust store (attestation.TestStore
// when nil, attestation.Unchecked with NoAttestationStore), the
// commissioner's Scanners, the network, session and TCP options, OTA,
// and the fabric's FabricID, NodeID, CATs and IntermediateCA
// (controller.Config.FabricID, RootNodeID, CATs, IntermediateCA; a zero
// id is controller.New's to draw).
// opts.Registry and opts.Observe have no counterpart in a
// controller.Config, which takes the registry's node template only
// (controller.Config.Node): ControllerConfig fails the test when either is
// set rather than drop it; the caller sets Node on the returned
// configuration and observes the controller's registry after New
// (controller.Controller.Registry, with ManualStart for a node's events
// from its start).
//
// The caller edits the configuration as its program would, builds the
// controller with controller.New and closes it before the site closes —
// under [Site.Run] with a fake clock, as every call that waits on the
// network. With a fake clock New itself and the pairing run under
// Site.Run too. The site's devices resolve the controller by the operational
// record it publishes through the configuration's Advertiser; with another one
// a device's subscription re-establishment and an ICD Check-In do not find it.
//
// It is the composition of [Site.AddController] for the role's own
// composition root — matter.js's MockSite builds its controller as a
// ServerNode in the same environment (mock-site.ts:112 at 2fc8945be).
func (s *Site) ControllerConfig(opts ControllerOptions) controller.Config {
	s.tb.Helper()
	if opts.Registry != nil || opts.Observe != nil {
		s.tb.Fatal("fabrictest: ControllerConfig: ControllerOptions.Registry and Observe have no counterpart in a controller.Config; set Node on the returned configuration and observe the controller's Registry after New")
		return controller.Config{}
	}
	index := s.index()
	g := s.newGroup("controller " + strconv.Itoa(index))
	db, err := s.openControllerDB(index, g)
	if err != nil {
		s.tb.Fatalf("fabrictest: controller %d: %v", index, err)
	}
	if opts.Label == "" {
		opts.Label = "fabrictest"
	}
	cfg, err := s.controllerConfig(index, g, opts, db, s.controllerAdvertiser(index, s.controllerAddr(index)))
	if err != nil {
		s.tb.Fatalf("fabrictest: controller %d: %v", index, err)
	}
	return cfg
}

// controllerDB is a controller's database with its schemas (controller.New).
var controllerDB = storeimage.NewTemplate(storeimage.New(store.Apply), storeimage.New(sqlstore.Apply))

// openControllerDB opens the SQLite database of controller index in the
// site's directory as controller.OpenDB does, its calls counted in g and its
// tables there already; it is closed with the site.
func (s *Site) openControllerDB(index int, g *inflight.Group) (*sql.DB, error) {
	path := filepath.Join(s.dir, "controller"+strconv.Itoa(index)+".db")
	if err := controllerDB.Create(path); err != nil {
		return nil, err
	}
	db, err := openStore(g, path, "journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	s.onClose(func() { s.logTeardown(fmt.Sprintf("controller %d: close the store", index), db.Close()) })
	return db, nil
}

// openStore is store.OpenSQLite with the calls counted as g's work
// (inflight.StoreCalls), and without waiting for the disk: the file ends with
// the site.
func openStore(g *inflight.Group, path string, pragmas ...string) (*sql.DB, error) {
	return storeseam.Open(path, func(delta int64) { g.Add(inflight.StoreCalls, delta) }, append(pragmas, "synchronous(OFF)")...)
}

// controllerAddr is the address of controller index's socket on the
// site's network; nil on a loopback site, where New binds its own.
func (s *Site) controllerAddr(index int) *net.UDPAddr {
	if s.net == nil {
		return nil
	}
	return hostAddr(index)
}

// controllerConfig is the controller.Config of opts for host index on
// db: the one composition of [Site.ControllerConfig] and
// [Site.AddController]. On the site's network it opens the host's socket
// (Listener), which New closes, also when it fails; on loopback New binds
// the socket itself (Listen [::1]:0): with incoming TCP it binds the UDP
// and TCP pair and binds again while the port is taken for TCP, which it
// does only for a port it chose (controller/tcp.go bindTransports). A
// socket bound here left the TCP twin of its ephemeral port to chance — a
// TCP socket elsewhere on the machine holding the number failed New with
// EADDRINUSE.
func (s *Site) controllerConfig(index int, g *inflight.Group, opts ControllerOptions, db *sql.DB, adv *controllerAdvertiser) (controller.Config, error) {
	log := opts.Logger
	if log == nil {
		log = s.log
	}
	cfg := controller.Config{
		Version: cmp.Or(opts.Version, s.opts.Version),
		DB:      db, Attestation: trustStore(opts), VendorID: opts.VendorID, Label: opts.Label, Logger: log,
		FabricID: opts.FabricID, RootNodeID: opts.NodeID, CATs: opts.CATs, IntermediateCA: opts.IntermediateCA,
		Scanners: opts.Scanners, Advertiser: adv,
		Clock: s.hostClock(g), Networks: opts.Networks, OwnNetworkProfile: opts.OwnNetworkProfile,
		TCP: opts.TCP, Sessions: opts.Sessions, TransportPreference: opts.TransportPreference,
		Names: func(log *slog.Logger) (*discovery.Names, error) {
			return discovery.NewNames(newQueryConn(s), log), nil
		},
	}
	if opts.OTA != nil {
		ota := *opts.OTA
		cfg.OTA = &ota
	}
	if s.net == nil {
		cfg.Listen = loopbackListen
		return cfg, nil
	}
	cfg.OpenListener = func() (*udp.Listener, error) { return s.listen(index, g) }
	return cfg, nil
}
