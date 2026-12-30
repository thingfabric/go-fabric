// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package fabrictest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/controllerseam"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/transport/route"
)

// DefaultFabricID is the fabric a controller of the site administers when
// its options name none — matter.js MockSite.addController's admin fabric
// id 1 (mock-site.ts:117-120).
const DefaultFabricID datatype.FabricID = 1

// ControllerOptions configures [Site.AddController].
type ControllerOptions struct {
	// Version is the Matter version the controller speaks; "" is the
	// site's ([Options].Version).
	Version controller.Version
	// FabricID is the fabric the controller creates; 0 is
	// [DefaultFabricID].
	FabricID datatype.FabricID
	// NodeID is the controller's node id on the fabric, its root node id;
	// 0 is bridgetest.DefaultControllerNodeID (chip-tool's 112233).
	NodeID datatype.NodeID
	// VendorID is the fabric's admin vendor id; 0 is 0xFFF1.
	VendorID datatype.VendorID
	// Label is the fabric label of the controller's first start; empty
	// is "fabrictest". A [Controller.Restart] keeps the stored label.
	Label string
	// CATs are the CASE Authenticated Tags of the controller's NOC.
	CATs []uint32
	// IntermediateCA issues the fabric's NOCs under an ICAC (a 3-tier
	// PKI, ca.Config.IntermediateCA) — what a Joint Fabric administrator's
	// fabric needs (connectedhomeip jcm/DeviceCommissioner.cpp:204-213).
	IntermediateCA bool
	// Logger receives the controller's logs; nil is the site's logger.
	Logger *slog.Logger
	// Registry, when set, edits the configuration of the client node
	// registry before controller.New builds it, on every start of the
	// controller ([Controller.Restart] included): AutoStart (false unless
	// the edit sets it), the loggers, the node template. Its Store is the
	// node store on the controller's database, which keeps the nodes
	// across restarts; an edit may replace it, and makes the replacement
	// again on every start. [Site.ControllerConfig] fails the test when it
	// is set: a controller.Config takes the registry's node template only
	// (Node).
	Registry func(*client.RegistryConfig)
	// Observe, when set, is given the client node registry once it is
	// built, on every start of the controller ([Controller.Restart]
	// included), before anything starts a node: the place to register
	// the registry's node observers (client.Registry.OnNode…), which a
	// restart's new registry does not carry over. [Site.ControllerConfig]
	// fails the test when it is set: a controller.Config's registry is
	// observed on [controller.Controller.Registry] after New.
	Observe func(*client.Registry)
	// Scanners are the commissioner's scanners, told to forget a device it
	// commissioned (controller.Config.Scanners); nil is none.
	Scanners []commissioner.CommissionedScanner
	// Attestation is the commissioner's trust store; nil is
	// attestation.TestStore (the CSA test PAAs, test roots accepted).
	Attestation attestation.PAAStore
	// NoAttestationStore commissions with attestation.Unchecked() —
	// matter.js's controller without a DclCertificateService: every
	// attestation carries the DclServiceUnavailable warning. It overrides
	// Attestation.
	NoAttestationStore bool
	// Networks overrides the network profiles' templates (matter.js
	// `network: { profiles }`, NetworkServer.ts:260 at 2fc8945be); nil keeps
	// the defaults.
	Networks *peer.ProfilesConfig
	// OwnNetworkProfile is the profile of our own network, whose margin
	// pads every exchange's sends (ownNetworkProfileId,
	// NetworkServer.ts:254); "" is "fast".
	OwnNetworkProfile string
	// TCP is the controller's TCP roles (controller.TCPConfig). TCP runs
	// over kernel sockets: it needs a site with Options.Loopback, as a
	// device with TCP does.
	TCP controller.TCPConfig
	// Sessions are the controller's own session intervals, reported in its
	// handshakes (controller.Config.Sessions); nil is the defaults.
	Sessions *controller.SessionIntervals
	// TransportPreference is each peer's preferred transport
	// (controller.Config.TransportPreference).
	TransportPreference route.Transport
	// OTA turns on controller.New's OTA push (controller.Config.OTA): the
	// provider on the controller's own identity.
	OTA *controller.OTAConfig
}

// Controller is an in-process Matter controller of a site: the module's
// own controller (controller/, ADR 0020) built by controller.New, as a
// program builds it, on the composition [Site.ControllerConfig] hands a
// program — the controller's socket on the site's network, the DNS-SD
// cache on the site's answers, the site's clock, a SQLite database of its
// own in the site's directory — with its nodes left stopped
// (controller.Config.ManualStart). matter.js's MockSite.addController
// builds a ServerNode with the controller behavior (mock-site.ts:112);
// this is the Go equivalent. It is safe for concurrent use.
type Controller struct {
	site  *Site
	index int
	opts  ControllerOptions
	// group counts the work in hand of the controller's stack
	// (internal/inflight), kept across restarts.
	group *inflight.Group
	// db keeps the certificate authority, the fabric, the CASE resumption
	// records and the client nodes across a [Controller.Restart] — what
	// matter.js's MockStorageService keeps of a ServerNode stopped and
	// started again. It is closed with the site.
	db *sql.DB
	// adv is the controller's advertiser on the site, kept across
	// restarts.
	adv *controllerAdvertiser

	// mu guards the running controller and the components read from it
	// against [Controller.Restart] for the site's resolver, which reads
	// them from the devices' goroutines. The components are read once
	// New returned and stay readable after a Close, as the controller's
	// own accessors do not.
	mu     sync.RWMutex
	ctrl   *controller.Controller
	stack  controllerseam.Stack
	fabric *commissioner.Fabric
	set    *peer.Set
	com    *commissioner.Commissioner
	reg    *client.Registry
	// started is set once the first start succeeded: a restart names no
	// label (start).
	started bool
	once    sync.Once
}

// AddController builds a controller and returns it, closed with the site.
// It commissions nothing until asked ([Controller.Commission]); a
// controller that fails to build fails the test.
func (s *Site) AddController(opts ControllerOptions) *Controller {
	s.tb.Helper()
	if opts.FabricID == 0 {
		opts.FabricID = DefaultFabricID
	}
	if opts.NodeID == 0 {
		opts.NodeID = bridgetest.DefaultControllerNodeID
	}
	if opts.VendorID == 0 {
		opts.VendorID = bridgetest.DefaultAdminVendorID
	}
	if opts.Label == "" {
		opts.Label = "fabrictest"
	}
	if opts.Logger == nil {
		opts.Logger = s.log
	}
	c := &Controller{site: s, index: s.index(), opts: opts}
	c.group = s.newGroup("controller " + strconv.Itoa(c.index))
	db, err := s.openControllerDB(c.index, c.group)
	if err != nil {
		s.tb.Fatalf("fabrictest: controller %d: %v", c.index, err)
	}
	c.db, c.adv = db, s.controllerAdvertiser(c.index, s.controllerAddr(c.index))
	if err := c.start(); err != nil {
		c.Close()
		s.tb.Fatalf("fabrictest: controller %d: %v", c.index, err)
	}
	s.mu.Lock()
	s.controllers = append(s.controllers, c)
	s.mu.Unlock()
	s.onClose(c.Close)
	return c
}

// start builds the controller with controller.New on its database and
// address. A New that fails has closed what it built, the socket among
// it: a host whose start failed holds no address, so the next start (a
// Restart, a test's retry) can listen.
func (c *Controller) start() error {
	cfg, err := c.site.controllerConfig(c.index, c.group, c.opts, c.db, c.adv)
	if err != nil {
		return err
	}
	// The nodes stay stopped, as before the harness built through New: a
	// test starts them (client.Registry.Start, with AutoStart set by
	// Registry) or starts one.
	cfg.ManualStart = true
	c.mu.RLock()
	restart := c.started
	c.mu.RUnlock()
	if restart {
		// The label is the fabric's on its first start; a restart keeps
		// the stored one, which client.Registry.SetFabricLabel may have
		// changed — New sets a label it is given on the loaded fabric too
		// (commissioner.FabricAuthority.DefaultFabric).
		cfg.Label = ""
	}
	controllerseam.EditRegistry(&cfg, func(rc *client.RegistryConfig) {
		rc.AutoStart = false
		if c.opts.Registry != nil {
			c.opts.Registry(rc)
		}
	})
	ctrl, err := controller.New(context.Background(), cfg)
	if err != nil {
		return err
	}
	reg := ctrl.Registry()
	if c.opts.Observe != nil {
		c.opts.Observe(reg)
	}
	c.mu.Lock()
	c.ctrl, c.stack = ctrl, controllerseam.StackOf(ctrl)
	c.fabric, c.set, c.com, c.reg = ctrl.Fabric(), ctrl.Peers(), ctrl.Commissioner(), reg
	c.started = true
	c.mu.Unlock()
	return nil
}

// trustStore is the commissioner's attestation trust store of opts:
// Unchecked with NoAttestationStore, opts.Attestation when set, and the
// CSA test PAAs otherwise — the test set named here, since controller.New
// takes no nil store.
func trustStore(opts ControllerOptions) attestation.PAAStore {
	switch {
	case opts.NoAttestationStore:
		return attestation.Unchecked()
	case opts.Attestation != nil:
		return opts.Attestation
	}
	return attestation.TestStore()
}

// Close stops the controller. It is idempotent.
func (c *Controller) Close() {
	c.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		// The controller's Close waits for work that needs the clock: a
		// CASE attempt in flight awaits the acknowledgement of its last
		// StatusReport, which the device sends standalone after its ACK
		// timeout. With a fake clock the close runs under Site.Run, as
		// Restart's does, so that timer fires instead of the close
		// waiting on a clock nobody moves.
		err := c.site.Run(ctx, func(ctx context.Context) error { return c.shutdown(ctx) })
		c.site.logTeardown(fmt.Sprintf("controller %d: close", c.index), err)
	})
}

// Restart stops the controller and starts it again on its database and
// address — matter.js's controller ServerNode stopped and started again
// on its MockStorageService (the "after the controller restarts" cases of
// ClientNodeTest.ts): controller.Close, then controller.New on the same
// database. The certificate authority, the fabric, the CASE resumption
// records and the client nodes survive; the exchange manager, DNS-SD
// cache, peer set, subscriptions, commissioner and registry are new, the
// registry restoring the stored nodes. A pair's transport belongs to the
// stopped controller; use the registry's nodes after a restart. A site on
// loopback sockets gives the controller a new port.
func (c *Controller) Restart(ctx context.Context) error {
	// The controller's Close waits for timers of its own (a
	// subscription's last exchange); with a fake clock it runs under
	// Site.Run.
	var stopErr error
	if err := c.site.Run(ctx, func(ctx context.Context) error {
		stopErr = c.shutdown(ctx)
		return nil
	}); err != nil {
		return fmt.Errorf("fabrictest: restart controller %d: %w", c.index, err)
	}
	c.site.logTeardown(fmt.Sprintf("controller %d: restart: stop", c.index), stopErr)
	//nolint:contextcheck // the new controller's services run under contexts of their own, as at AddController
	if err := c.start(); err != nil {
		return fmt.Errorf("fabrictest: restart controller %d: %w", c.index, err)
	}
	return nil
}

// shutdown closes the running controller, leaving its database, and
// returns what its Close reported. The controller is read under the lock
// and closed outside it, so the site's resolver is not held up while the
// stack winds down.
func (c *Controller) shutdown(ctx context.Context) error {
	c.mu.RLock()
	ctrl := c.ctrl
	c.mu.RUnlock()
	if ctrl == nil {
		return nil
	}
	return ctrl.Close(ctx)
}

// Index is the controller's host index on the site, from 1.
func (c *Controller) Index() int { return c.index }

// Addr is the controller's UDP address. The site's resolver reads it from
// the devices' goroutines, also while [Controller.Restart] replaces the
// controller.
func (c *Controller) Addr() *net.UDPAddr {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ctrl == nil {
		return nil
	}
	return c.ctrl.Addr()
}

// CA is the controller's certificate authority.
func (c *Controller) CA() *ca.CA {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.stack.CA
}

// Fabric is the controller's fabric.
func (c *Controller) Fabric() *commissioner.Fabric {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.fabric
}

// Commissioner is the controller's commissioner.
func (c *Controller) Commissioner() *commissioner.Commissioner {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.com
}

// Registry is the controller's client node registry — matter.js's Peers,
// the controller ServerNode's container of client nodes.
func (c *Controller) Registry() *client.Registry {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.reg
}

// answers reports whether the controller is node nodeID of the fabric
// with compressedFabricID.
func (c *Controller) answers(compressedFabricID [8]byte, nodeID datatype.NodeID) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.fabric != nil && c.fabric.Identity.CompressedFabricID == compressedFabricID && c.opts.NodeID == nodeID
}

// CommissionOptions configures [Controller.Commission].
type CommissionOptions struct {
	// NodeID is the node id the device is assigned; 0 lets the
	// commissioner draw a random one no peer of the fabric has.
	NodeID datatype.NodeID
	// Edit, when set, edits the commissioner's options before the flow
	// runs: an attestation policy, a regulatory location, a timeout.
	Edit func(*commissioner.Options)
}

// Commission commissions d onto the controller's fabric — the commissioner's
// on-network flow over d's address, PASE through CommissioningComplete
// over CASE — and returns the pair, whose peer holds the CASE session.
// It returns only once d lists that CASE session as established
// (node.Node.Sessions): the device completes its side of CASE after the
// Success that lets the controller go on, and lists no session still
// establishing, so without the wait a test reading the device's sessions
// right after the call could find none. The wait is bounded by ctx. A device
// whose attestation has findings, as the site's test certificates have, is
// accepted (attestation.AcceptUnjudged) unless opts.Edit sets another policy.
// With a fake site clock it runs under [Site.Run] and the wait under
// [Site.Eventually].
func (c *Controller) Commission(ctx context.Context, d *Device, opts CommissionOptions) (*Pair, error) {
	// One stack for the whole call, read under the lock a Restart takes.
	c.mu.RLock()
	fabric, com, set := c.fabric, c.com, c.set
	c.mu.RUnlock()
	o := commissioner.Options{
		Fabric: fabric, Passcode: d.Passcode(), NodeID: opts.NodeID, Addresses: []*net.UDPAddr{d.Addr()},
		Logger: c.opts.Logger, OnAttestationFailure: attestation.Policy{On: attestation.AcceptUnjudged},
	}
	if opts.Edit != nil {
		opts.Edit(&o)
	}
	res, err := runValue(ctx, c.site, func(ctx context.Context) (commissioner.Result, error) {
		return com.Commission(ctx, o)
	})
	if err != nil {
		return nil, fmt.Errorf("fabrictest: commission device %d: %w", d.index, err)
	}
	p := set.Get(res.Address)
	if p == nil {
		return nil, errors.New("fabrictest: the commissioned device has no peer")
	}
	if err := c.awaitDeviceSession(ctx, d, res.Address.NodeID); err != nil {
		return nil, fmt.Errorf("fabrictest: commission device %d: %w", d.index, err)
	}
	return &Pair{Controller: c, Device: d, Address: res.Address, peer: p, interaction: com.Interaction(p)}, nil
}

// awaitDeviceSession waits, bounded by ctx and on the site's clock
// ([Site.Eventually]), until d lists an established CASE session between
// the controller and d's node deviceNodeID on the controller's fabric.
// The device completes its side of CASE after the Success that lets the
// controller go on (bridge/securechannel.go, completeEstablishment after
// the send), and lists no session still establishing
// (operational.Manager.Sessions).
//
// The fabric is told by the controller's compressed fabric id, as the
// device stores it: every controller defaults to one node id, so peer and
// local node ids alone match a session on another controller's fabric of
// the same device ([Pair.Grant]).
func (c *Controller) awaitDeviceSession(ctx context.Context, d *Device, deviceNodeID datatype.NodeID) error {
	c.mu.RLock()
	controllerNodeID := c.opts.NodeID
	var cfid [8]byte
	if c.fabric != nil {
		cfid = c.fabric.Identity.CompressedFabricID
	}
	c.mu.RUnlock()
	return c.site.Eventually(ctx, "the device's CASE session with the controller", func() bool {
		index, ok := d.fabricIndexOf(ctx, cfid, deviceNodeID)
		return ok && d.listsCASESession(func(fabric datatype.FabricIndex, peer, local datatype.NodeID) bool {
			return fabric == index && peer == controllerNodeID && local == deviceNodeID
		})
	})
}

// Pair is a controller and a device of one site: commissioned
// ([Site.CommissionedPair], [Controller.Commission]) or not
// ([Site.UncommissionedPair]).
type Pair struct {
	Controller *Controller
	Device     *Device
	// Address is the device's peer address on the controller's fabric;
	// zero before commissioning.
	Address client.PeerAddress

	// The pair's transport — the client machinery's peer, interaction and
	// PASE session — is the module's seam (internal/fabrictestseam), not
	// the harness's API: a host's test reaches the device through the
	// wire helpers and [Pair.Node].
	peer        *peer.Peer
	interaction *interaction.Interaction
	paseSession *exchange.Session
}

// Commissioned reports whether the pair's device is commissioned.
func (p *Pair) Commissioned() bool { return p.peer != nil }

// Node is the controller's client node of the device — the registry's
// node for its peer address, created bound to the peer, neither started
// nor subscribed (client.Registry.ForAddress).
func (p *Pair) Node() (*client.Node, error) {
	if !p.Commissioned() {
		return nil, errors.New("fabrictest: the pair is not commissioned")
	}
	return p.Controller.Registry().ForAddress(context.Background(), p.Address, "")
}

// PairOptions configures [Site.CommissionedPair] and
// [Site.UncommissionedPair] — matter.js MockSite.PairOptions
// (mock-site.ts:244).
type PairOptions struct {
	// Device is the device's topology.
	Device Topology
	// Controller configures the controller.
	Controller ControllerOptions
	// Commission configures the commissioning of a commissioned pair.
	Commission CommissionOptions
}

// pairTimeout bounds the commissioning of [Site.CommissionedPair] —
// MockSite.addCommissionedPair's 90 s (mock-site.ts:170), on the wall clock.
const pairTimeout = 90 * time.Second

// UncommissionedPair adds a controller and a device without commissioning
// them — MockSite.addUncommissionedPair (mock-site.ts:144).
func (s *Site) UncommissionedPair(opts PairOptions) *Pair {
	s.tb.Helper()
	c := s.AddController(opts.Controller)
	d := s.AddDevice(opts.Device)
	return &Pair{Controller: c, Device: d}
}

// CommissionedPair is a new controller with a new device on its fabric —
// MockSite.addCommissionedPair (mock-site.ts:156). A failed commissioning
// fails the test.
func (s *Site) CommissionedPair(opts PairOptions) *Pair {
	s.tb.Helper()
	u := s.UncommissionedPair(opts)
	ctx, cancel := context.WithTimeout(context.Background(), pairTimeout)
	defer cancel()
	p, err := u.Controller.Commission(ctx, u.Device, opts.Commission)
	if err != nil {
		s.tb.Fatal(err)
	}
	return p
}
