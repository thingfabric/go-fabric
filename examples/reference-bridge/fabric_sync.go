// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/interaction"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	admindef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	binfodef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	commctrldef "thingfabric.dev/go-fabric/cluster/spec/commissionercontrol"
	descriptordef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/surface"
)

// --fabric-sync-sim (TESTING ONLY): the daemon as a fabric-synchronizing
// administrator, for the CCTRL, ECOINFO and MCORE_FS certification cases. The
// module has the parts — the CommissionerControl server, the controller, the
// Bridged Node device — and this file is the logic between them; the module
// itself implements no Fabric Synchronization.
//
//   - CommissionerControl on the Aggregator: a request waits for the operator
//     (FabricSyncApprove); an approved client's node is commissioned onto the
//     fabric of a controller in this process.
//   - A node the operator pairs (FabricSyncPairDevice) is bridged: one Bridged
//     Node endpoint with the node's own BasicInformation, an
//     AdministratorCommissioning that passes the commands on to the node and
//     follows its window, and an EcosystemInformation entry.
//   - Another administrator's Aggregator is paired without being bridged
//     (FabricSyncAddBridge); a device behind it is taken over by opening its
//     window through that Aggregator's endpoint (FabricSyncSyncFrom).
//
// The controller's fabric lives in memory: a restart starts without paired
// nodes, and what they held of the old fabric is not removed.

// Time limits of the simulation.
const (
	// fabricSyncPair bounds one pairing, the search included.
	fabricSyncPair = 60 * time.Second
	// fabricSyncRequest bounds the wait for a request to approve, which
	// arrives on another goroutine than the operator's command.
	fabricSyncRequest = 5 * time.Second
	// fabricSyncWindow is the window opened through another administrator.
	fabricSyncWindow = 180
	// fabricSyncRelease bounds giving back a node whose bridging failed, which
	// runs even where the command's own time is over.
	fabricSyncRelease = 10 * time.Second
)

// fabricSyncDB is the controller's store in memory, as [surfaceDB] is the
// node's.
const fabricSyncDB = "file:reference-bridge-fabric-sync?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

// bridgedEndpoints is what the simulation needs of the node's Aggregator.
type bridgedEndpoints interface {
	Add(ctx context.Context, ep node.Endpoint) error
	Remove(ctx context.Context, key device.SourceKey) error
}

// demoFabricSync is the simulated administrator. Its commands come one after
// the other, as the app pipe reads them (readPipe).
type demoFabricSync struct {
	logger *slog.Logger
	// version is the daemon's, the bridged nodes' with it.
	version surface.Version
	options func(key, name string) device.Options
	// requests are the approval requests waiting for the operator.
	requests chan approvalRequest

	mu   sync.Mutex
	ctrl *controller.Controller
	agg  bridgedEndpoints
	// fabrics lists the node's fabrics, whose ecosystem the bridged nodes
	// belong to.
	fabrics func(context.Context) []datatype.FabricIndex
	// remote is the Aggregator of another administrator, nil without one.
	remote *client.Node
	// synced are the nodes on the simulation's fabric that are bridged, or
	// that a removal has not taken off it yet; oldest first.
	synced []*syncedNode
}

var (
	_ node.CommissioningApprover = (*demoFabricSync)(nil)
	_ node.ReverseCommissioner   = (*demoFabricSync)(nil)
)

type approvalRequest struct {
	mattercore.CommissioningApprovalRequest
	approved chan struct{}
}

func newDemoFabricSync(f *fleet, logger *slog.Logger) *demoFabricSync {
	return &demoFabricSync{logger: logger, version: f.surface.Version, options: f.bridged, requests: make(chan approvalRequest)}
}

// applyFabricSync adds the simulation with --fabric-sync-sim.
func applyFabricSync(cfg *node.Config, f flags, devices *fleet, logger *slog.Logger) {
	if f.fabricSyncSim {
		devices.fabricSync = newDemoFabricSync(devices, logger)
		devices.fabricSync.configure(cfg)
	}
}

// configure mounts CommissionerControl on the Aggregator.
func (s *demoFabricSync) configure(cfg *node.Config) {
	cfg.CommissionerControl = &node.CommissionerControlConfig{
		Approver: s, Commissioner: s,
		SupportedDeviceCategories: commctrldef.SupportedDeviceCategoryFabricSynchronization,
	}
}

// openFabricSyncDB opens the store in memory; controller.OpenDB would open a
// file, whatever the name.
func openFabricSyncDB() (*sql.DB, error) {
	db, err := sql.Open("sqlite", fabricSyncDB)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // the store is gone when its last connection closes
	return db, nil
}

// openFabricSyncController is the controller of the simulation, at the
// daemon's version v: a fabric of its own in memory, on a port of its own.
func openFabricSyncController(ctx context.Context, v surface.Version, logger *slog.Logger) (*controller.Controller, func(), error) {
	db, err := openFabricSyncDB()
	if err != nil {
		return nil, nil, err
	}
	c, err := controller.New(ctx, controller.Config{
		Version: v,
		DB:      db, Attestation: attestation.TestStore(), Listen: "[::]:0", Label: "fabric-sync-sim", Logger: logger,
		// The simulation's nodes are in this process, which has one responder
		// of its own: nothing outside needs to find this fabric.
		Advertiser: mdns.NewNoop(),
	})
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return c, func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = c.Close(ctx)
		_ = db.Close()
	}, nil
}

// attach hands the simulation what it acts on, before the node starts.
func (s *demoFabricSync) attach(n *node.Node) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agg = n.Aggregator()
	s.fabrics = func(ctx context.Context) []datatype.FabricIndex {
		recs, err := n.Store().ListFabrics(ctx)
		if err != nil {
			s.logger.Warn("fabricsync.fabrics", slog.Any("err", err))
		}
		out := make([]datatype.FabricIndex, 0, len(recs))
		for i := range recs {
			out = append(out, recs[i].FabricIndex)
		}
		return out
	}
}

func (s *demoFabricSync) use(c *controller.Controller) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctrl = c
}

func (s *demoFabricSync) controller() (*controller.Controller, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctrl == nil {
		return nil, errors.New("fabric sync: no controller runs")
	}
	return s.ctrl, nil
}

// --- CommissionerControl -------------------------------------------------------

// Approve implements [node.CommissioningApprover]: the request waits for the
// operator.
func (s *demoFabricSync) Approve(ctx context.Context, req mattercore.CommissioningApprovalRequest) (bool, error) {
	r := approvalRequest{req, make(chan struct{})}
	select {
	case s.requests <- r:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	select {
	case <-r.approved:
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// approve is the operator's approval of the waiting request.
func (s *demoFabricSync) approve(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, fabricSyncRequest)
	defer cancel()
	select {
	case r := <-s.requests:
		close(r.approved)
		return nil
	case <-ctx.Done():
		return errors.New("FabricSyncApprove: no commissioning request waits")
	}
}

// CommissionNode implements [node.ReverseCommissioner]: the node that opened
// the window is found by its discriminator and commissioned. One that
// advertises another vendor or product than the request named is refused, and
// with it the request is over.
func (s *demoFabricSync) CommissionNode(ctx context.Context, rc mattercore.ReverseCommissioning) error {
	c, err := s.controller()
	if err != nil {
		return err
	}
	found, err := c.DiscoverWith(ctx, discovery.ByLongDiscriminator(rc.Discriminator), rc.ResponseTimeout, controller.DiscoverOptions{First: true})
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return fmt.Errorf("the client opened no window within %v", rc.ResponseTimeout)
	}
	if id := found[0].AdvertisedIdentity(); !rc.Request.Matches(id.VendorID, id.ProductID) {
		return fmt.Errorf("the node in the window is 0x%04X/0x%04X, the request named 0x%04X/0x%04X",
			uint16(id.VendorID), id.ProductID, uint16(rc.Request.VendorID), rc.Request.ProductID)
	}
	n, err := c.Pair(ctx, controller.Discovered(found[0], rc.Passcode), controller.PairOptions{OnAttestationFailure: fabricSyncAttestation})
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.remote = n
	s.mu.Unlock()
	return nil
}

// --- the operator's commands ---------------------------------------------------

// pairDevice commissions the device a setup code names and bridges it.
func (s *demoFabricSync) pairDevice(ctx context.Context, code string) error {
	if err := s.pairAndBridge(ctx, code, ""); err != nil {
		return fmt.Errorf("FabricSyncPairDevice: %w", err)
	}
	return nil
}

// addBridge commissions another administrator's Aggregator.
func (s *demoFabricSync) addBridge(ctx context.Context, code string) error {
	n, err := s.pair(ctx, code)
	if err != nil {
		return fmt.Errorf("FabricSyncAddBridge: %w", err)
	}
	s.mu.Lock()
	s.remote = n
	s.mu.Unlock()
	return nil
}

// syncFrom takes over the device behind an endpoint of the other
// administrator's Aggregator: its window is opened through that endpoint, and
// what the device does not say about itself — a UniqueID — is taken from it,
// so that both administrators name the device alike.
func (s *demoFabricSync) syncFrom(ctx context.Context, ep datatype.EndpointNumber) error {
	s.mu.Lock()
	remote := s.remote
	s.mu.Unlock()
	if remote == nil {
		return errors.New("FabricSyncSyncFrom: no other administrator's bridge is paired")
	}
	code, req, err := newWindow()
	if err != nil {
		return err
	}
	if _, err := remote.Invoke(ctx, ep, req, client.InvokeOptions{Timed: true}); err != nil {
		return fmt.Errorf("FabricSyncSyncFrom: open the window of the device behind endpoint %d: %w", ep, err)
	}
	r, err := remote.Read(ctx, client.ReadRequest{
		Attributes:           []client.AttributePath{client.AttributeAt(ep, bdbidef.ClusterID, bdbidef.AttrUniqueId)},
		IncludeKnownVersions: true,
	})
	if err != nil {
		return fmt.Errorf("FabricSyncSyncFrom: %w", err)
	}
	theirs, _ := bdbidef.StateFrom(r.Values(ep, bdbidef.ClusterID))
	if err := s.pairAndBridge(ctx, code, theirs.UniqueId); err != nil {
		return fmt.Errorf("FabricSyncSyncFrom: %w", err)
	}
	return nil
}

// pairAndBridge commissions a node and adds its endpoint. A node that cannot
// be bridged leaves the fabric again: no command would name it.
func (s *demoFabricSync) pairAndBridge(ctx context.Context, code, uniqueID string) error {
	n, err := s.pair(ctx, code)
	if err != nil {
		return err
	}
	sn := &syncedNode{node: n}
	s.mu.Lock()
	s.synced = append(s.synced, sn)
	s.mu.Unlock()
	if err := s.bridge(ctx, sn, uniqueID); err != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fabricSyncRelease)
		defer cancel()
		return errors.Join(err, s.release(ctx, sn))
	}
	return nil
}

// removeDevice ends the synchronisation of a bridged node: the endpoint goes,
// and the node leaves the simulation's fabric. 0 is the newest one. A removal
// that failed can be repeated, by the endpoint it had, and goes on where it
// stopped.
func (s *demoFabricSync) removeDevice(ctx context.Context, ep datatype.EndpointNumber) error {
	s.mu.Lock()
	at := len(s.synced) - 1
	if ep != 0 {
		at = slices.IndexFunc(s.synced, func(n *syncedNode) bool {
			return n.endpoint == ep
		})
	}
	if at < 0 {
		s.mu.Unlock()
		return fmt.Errorf("FabricSyncRemoveDevice: no synchronized node at endpoint %d", ep)
	}
	sn := s.synced[at]
	s.mu.Unlock()
	if err := s.release(ctx, sn); err != nil {
		return fmt.Errorf("FabricSyncRemoveDevice: %w", err)
	}
	return nil
}

// release takes a node off the bridge and off the simulation's fabric. The
// node is forgotten once both are done.
func (s *demoFabricSync) release(ctx context.Context, sn *syncedNode) error {
	s.mu.Lock()
	agg, ctrl := s.agg, s.ctrl
	s.mu.Unlock()
	if sn.bridged {
		if err := agg.Remove(ctx, sn.dev.Spec().StableKey); err != nil {
			return fmt.Errorf("the endpoint of the node stays: %w", err)
		}
		sn.bridged = false
		sn.unfollow()
	}
	if err := ctrl.Registry().Decommission(ctx, sn.node); err != nil {
		return fmt.Errorf("the node stays on the fabric: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.synced = slices.DeleteFunc(s.synced, func(n *syncedNode) bool { return n == sn })
	return nil
}

// fabricSyncAttestation takes a device whose attestation has no finding of
// level error: a certification run's devices carry the CSA's test
// certificates, which is a finding of itself.
var fabricSyncAttestation = attestation.Policy{Decide: func(_ context.Context, findings []attestation.Finding) (bool, string, error) {
	return !slices.ContainsFunc(findings, func(f attestation.Finding) bool { return f.Level == attestation.LevelError }), "", nil
}}

func (s *demoFabricSync) pair(ctx context.Context, code string) (*client.Node, error) {
	c, err := s.controller()
	if err != nil {
		return nil, err
	}
	if code == "" {
		return nil, errors.New("needs SetupCode")
	}
	return c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: fabricSyncAttestation})
}

// newWindow is a commissioning window of its own passcode and discriminator:
// the code that commissions a device in it and the command that opens it.
func newWindow() (code string, req admindef.OpenCommissioningWindowRequest, err error) {
	passcode, err := setup.RandomPasscode(rand.Reader)
	if err != nil {
		return "", req, err
	}
	d, err := rand.Int(rand.Reader, big.NewInt(node.MaxDiscriminator+1))
	if err != nil {
		return "", req, err
	}
	discriminator := uint16(d.Uint64()) //nolint:gosec // below 2^12
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return "", req, err
	}
	vc, err := spake2.NewVerifierContext(passcode, salt, spake2.IterationsMin)
	if err != nil {
		return "", req, err
	}
	l, err := vc.L.Bytes()
	if err != nil {
		return "", req, err
	}
	// The QR code: it carries the whole discriminator, of which a manual code
	// has four bits, and this daemon's own window may be open beside it.
	code, err = setup.QRCode(setup.Payload{DiscoveryCaps: setup.DiscoveryOnIP, Discriminator: discriminator, Passcode: passcode})
	return code, admindef.OpenCommissioningWindowRequest{
		CommissioningTimeout: fabricSyncWindow, PakePasscodeVerifier: append(vc.W0.FillBytes(make([]byte, spake2.VerifierW0Size)), l...),
		Discriminator: discriminator, Iterations: spake2.IterationsMin, Salt: salt,
	}, err
}

// --- a bridged node ------------------------------------------------------------

// syncedNode is a node on the simulation's fabric and the endpoint it is
// bridged as.
type syncedNode struct {
	node *client.Node
	dev  *device.BridgedNode
	// bridged is set while the Aggregator has dev; endpoint is the number dev
	// has or had there, 0 for a node that never was bridged.
	bridged  bool
	endpoint datatype.EndpointNumber
	fabrics  func(context.Context) []datatype.FabricIndex
	name     string
	// original is the endpoint of the node whose device types types are.
	original datatype.EndpointNumber
	types    []ecodef.DeviceTypeStruct
	synced   uint64
	stops    []func()
	// window serialises follow: two reports at once must not leave the older.
	window sync.Mutex
}

// bridge adds the endpoint of a node; uniqueID is another administrator's name
// for it, used where the node has none.
func (s *demoFabricSync) bridge(ctx context.Context, sn *syncedNode, uniqueID string) error {
	n := sn.node
	r, err := n.Read(ctx, client.ReadRequest{
		Attributes: []client.AttributePath{
			client.ClusterAt(0, binfodef.ClusterID), client.ClusterAt(0, admindef.ClusterID), client.ClusterAt(0, descriptordef.ClusterID),
		},
		IncludeKnownVersions: true,
	})
	if err != nil {
		return fmt.Errorf("read the node's information: %w", err)
	}
	info, _ := binfodef.StateFrom(r.Values(0, binfodef.ClusterID))
	window, _ := admindef.StateFrom(r.Values(0, admindef.ClusterID))
	original, types, err := deviceTypesOf(ctx, n, r)
	if err != nil {
		return err
	}
	if info.UniqueId != "" {
		uniqueID = info.UniqueId
	}

	s.mu.Lock()
	agg, fabrics := s.agg, s.fabrics
	s.mu.Unlock()
	sn.fabrics, sn.name, sn.original, sn.types, sn.synced = fabrics, info.NodeLabel, original, types, matterMicros(time.Now())
	if sn.name == "" {
		sn.name = info.ProductName
	}
	eco, err := node.NewEcosystemInformation(s.version, sn)
	if err != nil {
		return err
	}
	addr, _ := n.PeerAddress()
	opts := s.options(fmt.Sprintf("fabricsync-%016x", uint64(addr.NodeID)), "")
	opts.Conditions = append(opts.Conditions, string(schema.ConditionFabricSynchronizedNode))
	about := bdbidef.Patch{
		VendorName: &info.VendorName, VendorId: &info.VendorId, ProductName: &info.ProductName, ProductId: &info.ProductId,
		NodeLabel: &info.NodeLabel, HardwareVersion: &info.HardwareVersion, HardwareVersionString: &info.HardwareVersionString,
		SoftwareVersion: &info.SoftwareVersion, SoftwareVersionString: &info.SoftwareVersionString,
	}
	if uniqueID != "" {
		about.UniqueId = &uniqueID // without one the assembler's stands
	}
	sn.dev, err = device.NewBridgedNode(ctx, opts, bdbidef.Declare{Initial: about}, ecodef.Declare{HostServer: eco}, admindef.Declare{
		Initial: windowPatch(window),
		HandleOpenCommissioningWindow: func(ctx context.Context, req admindef.OpenCommissioningWindowRequest) (struct{}, error) {
			return struct{}{}, sn.pass(ctx, req)
		},
		HandleRevokeCommissioning: func(ctx context.Context, req admindef.RevokeCommissioningRequest) (struct{}, error) {
			return struct{}{}, sn.pass(ctx, req)
		},
	})
	if err != nil {
		return fmt.Errorf("the endpoint of node 0x%016X: %w", uint64(addr.NodeID), err)
	}
	sn.follow(ctx, s.logger)
	if err := agg.Add(ctx, sn.dev); err != nil {
		sn.unfollow()
		return err
	}
	ep, _ := sn.dev.EndpointNumber()
	s.mu.Lock()
	sn.bridged, sn.endpoint = true, ep
	s.mu.Unlock()
	s.logger.Info("fabricsync.bridged", slog.Uint64("node_id", uint64(addr.NodeID)), slog.Uint64("endpoint", uint64(ep)))
	return nil
}

// follow has the endpoint follow the node, whose window and connection the
// subscription reports. What the node reported before the observers were there
// is taken over at once.
func (sn *syncedNode) follow(ctx context.Context, logger *slog.Logger) {
	reach := func(ctx context.Context, state client.ConnectionState) {
		if err := sn.dev.SetReachable(ctx, state == client.Connected); err != nil {
			logger.Warn("fabricsync.reachable", slog.Any("err", err))
		}
	}
	sn.stops = append(sn.stops,
		sn.node.OnChanged(func(ctx context.Context) { sn.takeWindow(ctx, logger) }),
		sn.node.OnConnectionStateChanged(reach))
	sn.takeWindow(ctx, logger)
	reach(ctx, sn.node.ConnectionState())
}

// unfollow ends follow.
func (sn *syncedNode) unfollow() {
	for _, stop := range sn.stops {
		stop()
	}
	sn.stops = nil
}

// pass sends an administrator's command to the node and answers with the
// node's own status.
func (sn *syncedNode) pass(ctx context.Context, req spec.RequestPayload) error {
	_, err := sn.node.Invoke(ctx, 0, req, client.InvokeOptions{Timed: true})
	var status *interaction.StatusError
	if errors.As(err, &status) {
		if status.ClusterStatus != nil {
			return spec.ClusterErrorf(status.Status, *status.ClusterStatus, "the synchronized node: %w", err)
		}
		return spec.Errorf(status.Status, "the synchronized node: %w", err)
	}
	if err != nil {
		return spec.Errorf(contract.StatusFailure, "the synchronized node: %w", err)
	}
	return nil
}

// takeWindow sets the endpoint's window to the node's.
func (sn *syncedNode) takeWindow(ctx context.Context, logger *slog.Logger) {
	sn.window.Lock()
	defer sn.window.Unlock()
	cl := sn.node.Endpoint(0)
	if cl == nil || cl.Cluster(admindef.ClusterID) == nil {
		return
	}
	window, absent := admindef.StateFrom(cl.Cluster(admindef.ClusterID))
	if len(absent) > 0 {
		return
	}
	if err := sn.dev.AdministratorCommissioning().Set(ctx, windowPatch(window)); err != nil {
		logger.Warn("fabricsync.window", slog.Any("err", err))
	}
}

func windowPatch(w admindef.State) admindef.Patch {
	p := admindef.Patch{WindowStatus: &w.WindowStatus, AdminFabricIndex: new(spec.NullOf[datatype.FabricIndex]()), AdminVendorId: new(spec.NullOf[datatype.VendorID]())}
	if w.AdminFabricIndex != nil {
		p.AdminFabricIndex = new(spec.ValueOf(*w.AdminFabricIndex))
	}
	if w.AdminVendorId != nil {
		p.AdminVendorId = new(spec.ValueOf(*w.AdminVendorId))
	}
	return p
}

// deviceTypesOf is the endpoint the root's PartsList names first, with its
// device types, or the root where it names none; root is a report of the root's
// Descriptor. For a plain device that is its application endpoint, for a
// bridge its Aggregator.
func deviceTypesOf(ctx context.Context, n *client.Node, root *client.Report) (ep datatype.EndpointNumber, types []ecodef.DeviceTypeStruct, err error) {
	desc, _ := descriptordef.StateFrom(root.Values(0, descriptordef.ClusterID))
	if len(desc.PartsList) > 0 {
		ep = desc.PartsList[0]
		r, err := n.Read(ctx, client.ReadRequest{
			Attributes:           []client.AttributePath{client.AttributeAt(ep, descriptordef.ClusterID, descriptordef.AttrDeviceTypeList)},
			IncludeKnownVersions: true,
		})
		if err != nil {
			return 0, nil, fmt.Errorf("read the node's device types: %w", err)
		}
		desc, _ = descriptordef.StateFrom(r.Values(ep, descriptordef.ClusterID))
	}
	types = make([]ecodef.DeviceTypeStruct, 0, len(desc.DeviceTypeList))
	for _, d := range desc.DeviceTypeList {
		types = append(types, ecodef.DeviceTypeStruct{DeviceType: d.DeviceType, Revision: d.Revision})
	}
	return ep, types, nil
}

// matterMicros is t as an epoch-us: microseconds since 2000-01-01 UTC.
func matterMicros(t time.Time) uint64 {
	return uint64(t.Sub(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).Microseconds()) //nolint:gosec // after 2000
}

// fabricSyncLocation is the one place of the simulated ecosystem.
const fabricSyncLocation = "fabric-sync"

// EcosystemDevices implements [node.EcosystemDirectory]: the node, for every
// fabric of the bridge.
func (sn *syncedNode) EcosystemDevices(ctx context.Context) []ecodef.EcosystemDeviceStruct {
	fabrics := sn.fabrics(ctx)
	out := make([]ecodef.EcosystemDeviceStruct, 0, len(fabrics))
	for _, fabric := range fabrics {
		d := ecodef.EcosystemDeviceStruct{
			OriginalEndpoint: &sn.original, DeviceTypes: sn.types, UniqueLocationIds: []string{fabricSyncLocation}, UniqueLocationIdsLastEdit: sn.synced, FabricIndex: fabric,
		}
		if sn.name != "" {
			d.DeviceName, d.DeviceNameLastEdit = &sn.name, &sn.synced
		}
		if ep, ok := sn.dev.EndpointNumber(); ok {
			d.BridgedEndpoint = &ep
		}
		out = append(out, d)
	}
	return out
}

// EcosystemLocations implements [node.EcosystemDirectory].
func (sn *syncedNode) EcosystemLocations(ctx context.Context) []ecodef.EcosystemLocationStruct {
	fabrics := sn.fabrics(ctx)
	out := make([]ecodef.EcosystemLocationStruct, 0, len(fabrics))
	for _, fabric := range fabrics {
		out = append(out, ecodef.EcosystemLocationStruct{
			UniqueLocationId: fabricSyncLocation, LocationDescriptor: ecodef.Locationdesc{
				LocationName: "Synchronized devices", FloorNumber: spec.NullOf[int16](), AreaType: spec.NullOf[uint8](),
			},
			LocationDescriptorLastEdit: sn.synced, FabricIndex: fabric,
		})
	}
	return out
}

// --- the app pipe --------------------------------------------------------------

// pipe applies a fabric-sync command; nil without --fabric-sync-sim.
func (s *demoFabricSync) pipe(ctx context.Context, cmd pipeCommand) error {
	if s == nil {
		return fmt.Errorf("%s needs --fabric-sync-sim", cmd.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, fabricSyncPair)
	defer cancel()
	switch cmd.Name {
	case "FabricSyncApprove":
		return s.approve(ctx)
	case "FabricSyncPairDevice":
		return s.pairDevice(ctx, cmd.SetupCode)
	case "FabricSyncAddBridge":
		return s.addBridge(ctx, cmd.SetupCode)
	case "FabricSyncSyncFrom":
		return s.syncFrom(ctx, cmd.EndpointID)
	default: // FabricSyncRemoveDevice
		return s.removeDevice(ctx, cmd.EndpointID)
	}
}
