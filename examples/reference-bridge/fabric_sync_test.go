// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	admindef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	commctrldef "thingfabric.dev/go-fabric/cluster/spec/commissionercontrol"
	descriptordef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// syncSite is a site with daemons of --fabric-sync-sim and one controller that
// administers whatever it commissions, as the test harness of the cases does.
type syncSite struct {
	*fabrictest.Site
	t   *testing.T
	ctx context.Context
	th  *fabrictest.Controller
}

func newSyncSite(t *testing.T) *syncSite {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	// The simulation searches for a node while the test opens its window: a
	// clock that jumps to the next timer whenever the site is quiet would end
	// the search first.
	site := fabrictest.NewSite(t, fabrictest.Options{Clock: clock.System{}})
	return &syncSite{Site: site, t: t, ctx: ctx, th: site.AddController(fabrictest.ControllerOptions{})}
}

func (s *syncSite) must(what string, err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

func (s *syncSite) run(what string, fn func(context.Context) error) {
	s.t.Helper()
	s.must(what, s.Run(s.ctx, fn))
}

// syncDaemon is the daemon's node with the simulation and its controller, whose
// fabric is fabricID.
func (s *syncSite) syncDaemon(fabricID datatype.FabricID, discriminator uint16) (*fabrictest.Device, *demoFabricSync) {
	s.t.Helper()
	logger := slog.New(slog.DiscardHandler)
	dir := s.t.TempDir()
	f := newFleet(at16)
	sim := newDemoFabricSync(f, logger)
	actions, err := mattercore.NewActions(mattercore.ActionsConfig{Version: versiontest.Profile(), Host: f.actions})
	s.must("actions", err)
	applier := &otaApplier{vendorID: testVendorID, productID: testProductID, dir: filepath.Join(dir, "ota"), logger: logger}
	cfg := nodeConfig(flags{dbPath: filepath.Join(dir, "daemon.db"), listen: "127.0.0.1:0", label: "sync", salt: "go-fabric-ref-salt", iterations: 1000}, at16,
		20202021, discriminator, node.TCPConfig{}, applier, actions, logger)
	sim.configure(&cfg)
	d := s.AddNode(cfg)
	sim.attach(d.Node())
	sim.use(s.controller(fabricID))
	return d, sim
}

// controller is a controller of a program's own.
func (s *syncSite) controller(fabricID datatype.FabricID) *controller.Controller {
	s.t.Helper()
	var c *controller.Controller
	s.run("a controller", func(ctx context.Context) (err error) {
		c, err = controller.New(ctx, s.ControllerConfig(fabrictest.ControllerOptions{FabricID: fabricID}))
		return err
	})
	s.t.Cleanup(func() { _ = s.Run(context.Background(), c.Close) })
	return c
}

// lamp is a device of the site with information of its own.
func (s *syncSite) lamp(discriminator uint16, uniqueID string) *fabrictest.Device {
	s.t.Helper()
	light, err := device.NewOnOffLight(s.ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("lamp")})
	s.must("the lamp", err)
	return s.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{light}, Configure: func(cfg *node.Config) {
		cfg.Commissioning.Discriminator = discriminator
		cfg.ProductDescription = node.ProductDescription{VendorID: testVendorID, ProductID: 0x8005}
		cfg.BasicInformation.VendorName, cfg.BasicInformation.ProductName = "Lamps", "Lamp 5"
		cfg.BasicInformation.NodeLabel, cfg.BasicInformation.UniqueID = "Hall", uniqueID
		cfg.BasicInformation.HardwareVersion, cfg.BasicInformation.HardwareVersionString = 3, "three"
		cfg.BasicInformation.SoftwareVersion, cfg.BasicInformation.SoftwareVersionString = 4, "four"
	}})
}

func (s *syncSite) commission(d *fabrictest.Device) *client.Node {
	s.t.Helper()
	n, err := s.th.CommissionNode(s.ctx, d, client.CommissionOptions{Options: commissioner.Options{OnAttestationFailure: attestation.Policy{On: attestation.Accept}}})
	s.must("commission", err)
	return n
}

// read are the values n reports of a cluster, unfiltered by fabric.
func (s *syncSite) read(n *client.Node, ep datatype.EndpointNumber, cluster datatype.ClusterID) spec.AttributeValues {
	s.t.Helper()
	var out spec.AttributeValues
	s.run("read", func(ctx context.Context) error {
		r, err := n.Read(ctx, client.ReadRequest{
			Attributes: []client.AttributePath{client.ClusterAt(ep, cluster)}, IncludeKnownVersions: true,
		})
		if err == nil {
			out = r.Values(ep, cluster)
		}
		return err
	})
	return out
}

func (s *syncSite) parts(n *client.Node) []datatype.EndpointNumber {
	s.t.Helper()
	d, _ := descriptordef.StateFrom(s.read(n, 0, descriptordef.ClusterID))
	return d.PartsList
}

func (s *syncSite) pipe(sim *demoFabricSync, cmd pipeCommand) {
	s.t.Helper()
	s.run(cmd.Name, func(ctx context.Context) error { return sim.pipe(ctx, cmd) })
}

func codeOf(t *testing.T, d *fabrictest.Device) string {
	t.Helper()
	p, err := d.Node().SetupPayload()
	if err != nil {
		t.Fatal(err)
	}
	return p.QR
}

// TestFabricSyncBridgesAPairedNode: a node the operator pairs appears as one
// Bridged Node endpoint with the node's own information, an administrator
// opens the node's window through it and sees that window there, also when it
// was opened at the node; removing the node takes both away.
func TestFabricSyncBridgesAPairedNode(t *testing.T) {
	t.Parallel()
	s := newSyncSite(t)
	daemon, sim := s.syncDaemon(0x51, 3840)
	lamp := s.lamp(1111, "lamp-unique-id")
	bridge := s.commission(daemon)
	before := s.parts(bridge)

	s.pipe(sim, pipeCommand{Name: "FabricSyncPairDevice", SetupCode: codeOf(t, lamp)})
	after := s.parts(bridge)
	if len(after) != len(before)+1 {
		t.Fatalf("endpoints %v, then %v: want one more", before, after)
	}
	ep := after[len(after)-1]
	info, _ := bdbidef.StateFrom(s.read(bridge, ep, bdbidef.ClusterID))
	if info.VendorName != "Lamps" || info.VendorId != testVendorID || info.ProductName != "Lamp 5" || info.ProductId != 0x8005 || info.NodeLabel != "Hall" ||
		info.HardwareVersion != 3 || info.HardwareVersionString != "three" || info.SoftwareVersion != 4 || info.SoftwareVersionString != "four" ||
		info.UniqueId != "lamp-unique-id" {
		t.Errorf("the endpoint states %+v", info)
	}
	if devices := sim.synced[0].EcosystemDevices(s.ctx); len(devices) != 1 || *devices[0].DeviceName != "Hall" || *devices[0].BridgedEndpoint != ep ||
		devices[0].DeviceTypes[0].DeviceType != device.AggregatorID {
		t.Errorf("the ecosystem's devices are %+v", devices)
	}
	for _, attr := range []datatype.AttributeID{ecodef.AttrDeviceDirectory, ecodef.AttrLocationDirectory} {
		if v, ok := s.read(bridge, ep, ecodef.ClusterID).Value(attr); !ok || len(v.Children) != 1 {
			t.Errorf("attribute 0x%04X of the ecosystem reads as %+v, want one entry", attr, v)
		}
	}

	// The window through the bridged endpoint is the lamp's.
	code, req, err := newWindow()
	s.must("window", err)
	s.run("open the window through the bridge", func(ctx context.Context) error {
		_, err := bridge.Invoke(ctx, ep, req, client.InvokeOptions{Timed: true})
		return err
	})
	window := func() admindef.State {
		st, _ := admindef.StateFrom(s.read(bridge, ep, admindef.ClusterID))
		return st
	}
	s.must("the window at the bridged endpoint", s.Eventually(s.ctx, "the window's report", func() bool {
		return sim.synced[0].dev.AdministratorCommissioning().Get(s.ctx).WindowStatus == admindef.CommissioningWindowStatusEnhancedWindowOpen
	}))
	if w := window(); w.WindowStatus != admindef.CommissioningWindowStatusEnhancedWindowOpen || w.AdminFabricIndex == nil || *w.AdminFabricIndex != 1 {
		t.Errorf("the endpoint's window is %+v", w)
	}
	// A second one is refused with the lamp's own answer.
	err = s.Run(s.ctx, func(ctx context.Context) error {
		_, err := bridge.Invoke(ctx, ep, req, client.InvokeOptions{Timed: true})
		return err
	})
	var status *interaction.StatusError
	if !errors.As(err, &status) || status.ClusterStatus == nil || *status.ClusterStatus != uint8(admindef.StatusCodeBusy) {
		t.Errorf("a second window: %v, want the cluster status Busy", err)
	}

	// The window serves another administrator, whose own window the endpoint
	// shows as well.
	administrator := s.controller(0x61)
	var other *client.Node
	s.run("the other administrator", func(ctx context.Context) (err error) {
		other, err = administrator.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: fabricSyncAttestation})
		return err
	})
	s.run("the other administrator's window", func(ctx context.Context) error {
		_, err := other.OpenCommissioningWindow(ctx, 3*time.Minute, client.WindowOptions{})
		return err
	})
	s.must("the lamp's window", s.Eventually(s.ctx, "the other administrator's window", func() bool {
		w := sim.synced[0].dev.AdministratorCommissioning().Get(s.ctx)
		return w.AdminFabricIndex != nil && *w.AdminFabricIndex == 2
	}))
	if direct, _ := admindef.StateFrom(s.read(other, 0, admindef.ClusterID)); *window().AdminFabricIndex != *direct.AdminFabricIndex || *window().AdminVendorId != *direct.AdminVendorId {
		t.Errorf("the endpoint shows %+v, the lamp %+v", window(), direct)
	}

	s.pipe(sim, pipeCommand{Name: "FabricSyncRemoveDevice"})
	if now := s.parts(bridge); len(now) != len(before) {
		t.Errorf("endpoints %v after the removal, %v at the start", now, before)
	}
	if cs, _ := opcredsdef.StateFrom(s.read(other, 0, opcredsdef.ClusterID)); cs.CommissionedFabrics != 1 {
		t.Errorf("the lamp is on %d fabrics after the removal, want the other administrator's alone", cs.CommissionedFabrics)
	}
}

// TestFabricSyncCommissionsAnApprovedNode: a client's request waits for the
// operator; once approved, the node in the window the client opens is
// commissioned, and one of another product than the request named is not and
// leaves the next request a free slot.
func TestFabricSyncCommissionsAnApprovedNode(t *testing.T) {
	t.Parallel()
	s := newSyncSite(t)
	daemon, sim := s.syncDaemon(0x52, 3840)
	lamp := s.lamp(1111, "")
	bridge, target := s.commission(daemon), s.commission(lamp)
	var agg datatype.EndpointNumber
	for _, ep := range daemon.Node().Endpoints() {
		if ep.DeviceTypes[0].ID == device.AggregatorID {
			agg = ep.Endpoint
		}
	}
	fabrics := func() uint8 {
		cs, _ := opcredsdef.StateFrom(s.read(target, 0, opcredsdef.ClusterID))
		return cs.CommissionedFabrics
	}
	request := func(id uint64, vendor datatype.VendorID) {
		t.Helper()
		var window admindef.OpenCommissioningWindowRequest
		s.run("RequestCommissioningApproval", func(ctx context.Context) error {
			_, err := bridge.Invoke(ctx, agg, commctrldef.RequestCommissioningApprovalRequest{RequestId: id, VendorId: vendor, ProductId: 0x8005}, client.InvokeOptions{})
			return err
		})
		if got := approvals(daemon.Node(), id); got != 0 {
			t.Fatalf("request %d has %d results before the operator approved it", id, got)
		}
		s.pipe(sim, pipeCommand{Name: "FabricSyncApprove"})
		s.must("the approval", s.Eventually(s.ctx, "the result", func() bool { return approvals(daemon.Node(), id) == 1 }))
		s.run("CommissionNode", func(ctx context.Context) error {
			res, err := bridge.Invoke(ctx, agg, commctrldef.CommissionNodeRequest{RequestId: id, ResponseTimeoutSeconds: 30}, client.InvokeOptions{})
			if err != nil {
				return err
			}
			var resp commctrldef.ReverseOpenCommissioningWindowResponse
			if err := resp.DecodeTLV(res.Fields); err != nil {
				return err
			}
			window = admindef.OpenCommissioningWindowRequest{
				CommissioningTimeout: 180, PakePasscodeVerifier: resp.PakePasscodeVerifier, Discriminator: resp.Discriminator, Iterations: resp.Iterations, Salt: resp.Salt,
			}
			_, err = target.Invoke(ctx, 0, window, client.InvokeOptions{Timed: true})
			return err
		})
	}
	const another datatype.VendorID = 0x6006
	request(1, another)
	// Refused for what it is and not for the 30 s the client had.
	refused, cancel := context.WithTimeout(s.ctx, 20*time.Second)
	defer cancel()
	s.must("the refused node", s.Eventually(refused, "the slot free again", func() bool { return len(daemon.Node().CommissionerControl().MatterHeldFabrics()) == 0 }))
	if n := fabrics(); n != 1 {
		t.Fatalf("the node is on %d fabrics though the request named another vendor", n)
	}
	s.run("revoke", func(ctx context.Context) error { _, err := target.RevokeCommissioningWindow(ctx); return err })
	request(2, testVendorID)
	s.must("the commissioning", s.Eventually(s.ctx, "the second fabric", func() bool {
		recs, err := lamp.Node().Store().ListFabrics(s.ctx)
		return err == nil && len(recs) == 2 && len(daemon.Node().CommissionerControl().MatterHeldFabrics()) == 0
	}))

	if err := sim.pipe(s.ctx, pipeCommand{Name: "FabricSyncSyncFrom", EndpointID: 9}); err == nil {
		t.Error("a device behind an endpoint the other administrator does not have is synchronized")
	}
}

// approvals counts the successful results of a request.
func approvals(n *node.Node, id uint64) int {
	count := 0
	for _, e := range n.Events(node.EventQuery{}) {
		if r, ok := e.Payload.(commctrldef.CommissioningRequestResultEvent); ok && r.RequestId == id && r.StatusCode == contract.StatusSuccess {
			count++
		}
	}
	return count
}

// TestFabricSyncTakesOverFromAnotherAdministrator: a device bridged by another
// administrator is commissioned through that administrator's endpoint and
// bridged under the UniqueID the other gave it.
func TestFabricSyncTakesOverFromAnotherAdministrator(t *testing.T) {
	t.Parallel()
	s := newSyncSite(t)
	daemon, sim := s.syncDaemon(0x53, 3840)
	otherDaemon, other := s.syncDaemon(0x54, 2222)
	lamp := s.lamp(1111, "from-the-lamp")
	bridge, theirs := s.commission(daemon), s.commission(otherDaemon)
	s.pipe(other, pipeCommand{Name: "FabricSyncPairDevice", SetupCode: codeOf(t, lamp)})
	ep := s.parts(theirs)[len(s.parts(theirs))-1]

	s.must("the other bridge's window", otherDaemon.OpenWindow(s.ctx, 3*time.Minute))
	s.pipe(sim, pipeCommand{Name: "FabricSyncAddBridge", SetupCode: codeOf(t, otherDaemon)})
	before := s.parts(bridge)
	s.pipe(sim, pipeCommand{Name: "FabricSyncSyncFrom", EndpointID: ep})
	after := s.parts(bridge)
	if len(after) != len(before)+1 {
		t.Fatalf("endpoints %v, then %v: want one more", before, after)
	}
	mine, _ := bdbidef.StateFrom(s.read(bridge, after[len(after)-1], bdbidef.ClusterID))
	from, _ := bdbidef.StateFrom(s.read(theirs, ep, bdbidef.ClusterID))
	if mine.UniqueId == "" || mine.UniqueId != from.UniqueId {
		t.Errorf("UniqueID %q, the other administrator's is %q", mine.UniqueId, from.UniqueId)
	}
}

// TestFabricSyncFollowTakesWhatWasReportedBefore: a window the node reported
// while nothing watched it is on the endpoint once the endpoint follows.
func TestFabricSyncFollowTakesWhatWasReportedBefore(t *testing.T) {
	t.Parallel()
	s := newSyncSite(t)
	_, sim := s.syncDaemon(0x55, 3840)
	lamp := s.lamp(1111, "")
	s.pipe(sim, pipeCommand{Name: "FabricSyncPairDevice", SetupCode: codeOf(t, lamp)})
	sn := sim.synced[0]
	sn.unfollow()
	_, req, err := newWindow()
	s.must("window", err)
	s.run("open the lamp's window", func(ctx context.Context) error { return sn.pass(ctx, req) })
	const open = admindef.CommissioningWindowStatusEnhancedWindowOpen
	s.must("the report", s.Eventually(s.ctx, "the window in the node's image", func() bool {
		w, _ := admindef.StateFrom(sn.node.Endpoint(0).Cluster(admindef.ClusterID))
		return w.WindowStatus == open
	}))
	shown := func() admindef.CommissioningWindowStatusEnum {
		return sn.dev.AdministratorCommissioning().Get(s.ctx).WindowStatus
	}
	if got := shown(); got == open {
		t.Fatal("the endpoint shows the window though it does not follow")
	}
	sn.follow(s.ctx, slog.New(slog.DiscardHandler))
	if got := shown(); got != open {
		t.Errorf("the endpoint shows %v once it follows, want the open window", got)
	}
}

// onFabrics is the number of fabrics a device is on.
func (s *syncSite) onFabrics(d *fabrictest.Device) int {
	s.t.Helper()
	recs, err := d.Node().Store().ListFabrics(s.ctx)
	s.must("the device's fabrics", err)
	return len(recs)
}

// TestFabricSyncGivesBackANodeItCannotBridge: a node whose endpoint is refused
// leaves the simulation's fabric.
func TestFabricSyncGivesBackANodeItCannotBridge(t *testing.T) {
	t.Parallel()
	s := newSyncSite(t)
	daemon, sim := s.syncDaemon(0x56, 3840)
	first, second := s.lamp(1111, "the-same"), s.lamp(1222, "the-same")
	s.pipe(sim, pipeCommand{Name: "FabricSyncPairDevice", SetupCode: codeOf(t, first)})
	before := len(daemon.Node().Endpoints())
	code := codeOf(t, second)
	err := s.Run(s.ctx, func(ctx context.Context) error {
		return sim.pipe(ctx, pipeCommand{Name: "FabricSyncPairDevice", SetupCode: code})
	})
	if !errors.Is(err, endpoint.ErrUniqueIDShared) {
		t.Fatalf("the second lamp: %v, want its UniqueID refused", err)
	}
	s.must("the second lamp", s.Eventually(s.ctx, "the lamp off the fabric", func() bool { return s.onFabrics(second) == 0 }))
	if n := s.onFabrics(first); n != 1 || len(sim.synced) != 1 || len(daemon.Node().Endpoints()) != before {
		t.Errorf("the first lamp is on %d fabrics, %d nodes are held, %d endpoints served (%d before)", n, len(sim.synced), len(daemon.Node().Endpoints()), before)
	}
}

// refusingOnce is an Aggregator whose first Remove fails.
type refusingOnce struct {
	bridgedEndpoints
	err error
}

func (r *refusingOnce) Remove(ctx context.Context, key device.SourceKey) error {
	if err := r.err; err != nil {
		r.err = nil
		return err
	}
	return r.bridgedEndpoints.Remove(ctx, key)
}

// TestFabricSyncRemovalCanBeRepeated: a removal that fails at the Aggregator
// leaves the node bridged, one that fails at the node leaves it on the fabric,
// and the next command ends what is left.
func TestFabricSyncRemovalCanBeRepeated(t *testing.T) {
	t.Parallel()
	s := newSyncSite(t)
	daemon, sim := s.syncDaemon(0x57, 3840)
	lamp := s.lamp(1111, "")
	before := len(daemon.Node().Endpoints())
	s.pipe(sim, pipeCommand{Name: "FabricSyncPairDevice", SetupCode: codeOf(t, lamp)})
	remove := pipeCommand{Name: "FabricSyncRemoveDevice", EndpointID: sim.synced[0].endpoint}
	served := func() int { return len(daemon.Node().Endpoints()) }

	refused := errors.New("refused")
	sim.agg = &refusingOnce{sim.agg, refused}
	if err := s.Run(s.ctx, func(ctx context.Context) error { return sim.pipe(ctx, remove) }); !errors.Is(err, refused) {
		t.Fatalf("the removal: %v, want the Aggregator's refusal", err)
	}
	if served() != before+1 || s.onFabrics(lamp) != 1 || len(sim.synced[0].stops) == 0 {
		t.Fatalf("after the refusal %d endpoints are served, the lamp is on %d fabrics", served(), s.onFabrics(lamp))
	}

	s.must("stop the lamp", lamp.Stop(s.ctx))
	short, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	if err := s.Run(short, func(ctx context.Context) error { return sim.pipe(ctx, remove) }); err == nil {
		t.Fatal("a lamp that does not answer left the fabric")
	}
	if served() != before || len(sim.synced) != 1 {
		t.Fatalf("%d endpoints are served (%d before the pairing), %d nodes held", served(), before, len(sim.synced))
	}
	s.must("start the lamp", lamp.Start(s.ctx))
	s.pipe(sim, remove)
	s.must("the lamp", s.Eventually(s.ctx, "the lamp off the fabric", func() bool { return s.onFabrics(lamp) == 0 }))
	if len(sim.synced) != 0 {
		t.Errorf("%d nodes are still held", len(sim.synced))
	}
}

// TestFabricSyncStoreIsInMemory: the simulation's controller leaves no file, so
// that a daemon never finds the fabric of the one before.
func TestFabricSyncStoreIsInMemory(t *testing.T) {
	t.Chdir(t.TempDir())
	db, err := openFabricSyncDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE t (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir("."); err != nil || len(left) != 0 {
		t.Errorf("the store left %v (%v)", left, err)
	}
}

// TestFabricSyncCommandsNeedTheFlag: without --fabric-sync-sim every command
// names it.
func TestFabricSyncCommandsNeedTheFlag(t *testing.T) {
	t.Parallel()
	f := newFleet(at16)
	for _, name := range []string{"FabricSyncApprove", "FabricSyncPairDevice", "FabricSyncAddBridge", "FabricSyncSyncFrom", "FabricSyncRemoveDevice"} {
		if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: name}); err == nil || !strings.Contains(err.Error(), "--fabric-sync-sim") {
			t.Errorf("%s: %v, want a refusal naming the flag", name, err)
		}
	}
}
