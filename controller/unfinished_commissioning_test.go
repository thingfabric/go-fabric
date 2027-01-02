// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/peer"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/controllerseam"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// cutPairing is a site whose controller pairs a device and ends around the last
// step of the pairing.
type cutPairing struct {
	t    *testing.T
	site *fabrictest.Site
	dev  *fabrictest.Device
	cfg  controller.Config
}

func newCutPairing(t *testing.T) *cutPairing {
	t.Helper()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	return &cutPairing{t: t, site: site, dev: site.AddDevice(fabrictest.Topology{}), cfg: site.ControllerConfig(fabrictest.ControllerOptions{})}
}

func (p *cutPairing) run(fn func(ctx context.Context) error) error {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return p.site.Run(ctx, fn)
}

func (p *cutPairing) must(fn func(ctx context.Context) error) {
	p.t.Helper()
	if err := p.run(fn); err != nil {
		p.t.Fatal(err)
	}
}

func (p *cutPairing) open() (c *controller.Controller) {
	p.t.Helper()
	p.must(func(ctx context.Context) (err error) { c, err = controller.New(ctx, p.cfg); return err })
	return c
}

func (p *cutPairing) pair(c *controller.Controller, o controller.PairOptions) error {
	p.t.Helper()
	code := manualCode(p.t, p.dev)
	o.OnAttestationFailure = attestation.Policy{On: attestation.Accept}
	return p.run(func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(code), o)
		return err
	})
}

// restartedFrom closes c and opens a controller on the copy of its database.
func (p *cutPairing) restartedFrom(c *controller.Controller, path string) *controller.Controller {
	p.t.Helper()
	p.must(c.Close)
	p.cfg = p.site.ControllerConfig(fabrictest.ControllerOptions{}) // a socket of its own
	calls := inflight.Of(p.cfg.Clock)
	db, err := storeseam.Open(path, func(delta int64) { calls.Add(inflight.StoreCalls, delta) }, "journal_mode(WAL)")
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = db.Close() })
	p.cfg.DB = db
	c = p.open()
	p.t.Cleanup(func() { _ = p.run(c.Close) })
	return c
}

// unfinished is the one node c names as unfinished.
func (p *cutPairing) unfinished(c *controller.Controller) *client.Node {
	p.t.Helper()
	list, inv := c.UnfinishedCommissionings(), c.Inventory()
	if len(list) != 1 || len(inv) != 1 || inv[0].Node != list[0] || !inv[0].CommissioningUnfinished || list[0].SubscriptionActive() {
		p.t.Fatalf("unfinished %v, inventory %v: want the one node, not started", list, inv)
	}
	a, _ := list[0].PeerAddress()
	id := fmt.Sprintf("%016X", uint64(a.NodeID))
	var rep *controller.DiagnosticReport
	p.must(func(ctx context.Context) (err error) { rep, err = c.DiagnoseStartup(ctx); return err })
	named := func(f diagreport.Finding) bool {
		return !f.OK && f.Diagnosis.Code == diagreport.CodeCommissioningUnfinished && len(f.Identifiers) == 1 && strings.EqualFold(f.Identifiers[0].Value, id)
	}
	if !slices.ContainsFunc(rep.Findings, named) {
		p.t.Errorf("findings %+v: none names node %s", rep.Findings, id)
	}
	if pub, err := rep.JSON(diagreport.Public); err != nil || strings.Contains(strings.ToUpper(string(pub)), id) {
		p.t.Errorf("the public report names node %s (err %v)", id, err)
	}
	return list[0]
}

// ordinary fails unless n becomes a commissioned node with its subscription.
func (p *cutPairing) ordinary(n *client.Node) {
	p.t.Helper()
	if n.CommissioningUnfinished() || n.Record().CommissionedAt.IsZero() || p.fabrics() != 1 {
		p.t.Errorf("unfinished %v, commissioned at %v, %d fabrics on the device", n.CommissioningUnfinished(), n.Record().CommissionedAt, p.fabrics())
	}
	if err := p.site.Eventually(p.t.Context(), "the node is subscribed", n.SubscriptionActive); err != nil {
		p.t.Error(err)
	}
}

// fabrics is the number of fabrics the device holds.
func (p *cutPairing) fabrics() int {
	p.t.Helper()
	l, err := p.dev.Node().Store().ListFabrics(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	return len(l)
}

// afterCompletion copies the controller's database to path once the device
// answered CommissioningComplete, as a process that ends there leaves it.
func (p *cutPairing) afterCompletion(c func() *controller.Controller, path string) controller.PairOptions {
	return controller.PairOptions{Progress: func(ctx context.Context, s controller.PairingStep) {
		if s.Name == "GeneralCommissioning.Complete" && s.Phase == commissioner.StepSucceeded {
			if err := c().SnapshotStore(ctx, path); err != nil {
				p.t.Error(err)
			}
		}
	}}
}

// TestControllerNamesAnUnfinishedCommissioning: a controller that ended after
// the device took the fabric and before the node was stored as commissioned
// names the node at its next start, in its report too, and the host finishes
// the commissioning or takes the fabric off the device.
func TestControllerNamesAnUnfinishedCommissioning(t *testing.T) {
	t.Parallel()
	for name, settle := range map[string]func(p *cutPairing, c *controller.Controller, n *client.Node){
		"resumed": func(p *cutPairing, c *controller.Controller, n *client.Node) {
			p.must(func(ctx context.Context) error {
				return c.Registry().ResumeCommissioning(ctx, n, client.ResumeOptions{})
			})
			p.ordinary(n)
		},
		"decommissioned": func(p *cutPairing, c *controller.Controller, n *client.Node) {
			p.must(func(ctx context.Context) error { return c.Registry().Decommission(ctx, n) })
			if len(c.Nodes()) != 0 || p.fabrics() != 0 {
				t.Errorf("%d nodes, %d fabrics on the device, want none", len(c.Nodes()), p.fabrics())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newCutPairing(t)
			path := filepath.Join(t.TempDir(), "cut.db")
			c := p.open()
			if err := p.pair(c, p.afterCompletion(func() *controller.Controller { return c }, path)); err != nil {
				t.Fatal(err)
			}
			if len(c.UnfinishedCommissionings()) != 0 || c.Inventory()[0].CommissioningUnfinished {
				t.Fatal("a paired node is unfinished")
			}
			addr, _ := c.Nodes()[0].PeerAddress()
			c = p.restartedFrom(c, path)
			n := p.unfinished(c)
			if got, _ := n.PeerAddress(); got != addr {
				t.Fatalf("the node is named at %v, the device is at %v", got, addr)
			}
			settle(p, c, n)
		})
	}
}

// TestUnfinishedCommissioningTheDeviceRolledBack: the process ended before the
// device was told, and the fail-safe took the fabric back. The node cannot be
// resumed, its id is not given to another device, and the host forgets it; the
// device is then commissioned under the same id.
func TestUnfinishedCommissioningTheDeviceRolledBack(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	path := filepath.Join(t.TempDir(), "cut.db")
	c := p.open()
	const id = datatype.NodeID(0x1234)
	stop := errors.New("the process ends here")
	err := p.pair(c, controller.WithCommissioningEdit(controller.PairOptions{NodeID: id}, func(o *controller.CommissioningOptions) {
		o.BeforeComplete = func(ctx context.Context, _ commissioner.Result) error {
			return errors.Join(stop, c.SnapshotStore(ctx, path))
		}
	}))
	if !errors.Is(err, stop) || p.fabrics() != 0 {
		t.Fatalf("Pair = %v, %d fabrics on the device; want the fabric rolled back", err, p.fabrics())
	}
	if len(c.Nodes()) != 0 || len(c.UnfinishedCommissionings()) != 0 {
		t.Fatal("the commissioning that failed left a commissioned node")
	}
	c = p.restartedFrom(c, path)
	n := p.unfinished(c)
	err = p.run(func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return c.Registry().ResumeCommissioning(ctx, n, client.ResumeOptions{})
	})
	if err == nil || !n.CommissioningUnfinished() {
		t.Fatalf("ResumeCommissioning = %v, unfinished %v; the device has no fabric", err, n.CommissioningUnfinished())
	}
	again := func() error {
		if err := p.dev.OpenWindow(t.Context(), 10*time.Minute); err != nil {
			t.Fatal(err)
		}
		return p.pair(c, controller.PairOptions{NodeID: id, Address: p.dev.Addr()})
	}
	if err := again(); !errors.Is(err, commissioner.ErrNodeIDConflict) {
		t.Fatalf("Pair under the id of the unfinished node = %v, want ErrNodeIDConflict", err)
	}
	p.must(func(ctx context.Context) error { return c.Registry().Forget(ctx, n) })
	if err := again(); err != nil {
		t.Fatal(err)
	}
	if len(c.UnfinishedCommissionings()) != 0 || len(c.Nodes()) != 1 {
		t.Fatalf("%d nodes, want the one commissioned", len(c.Nodes()))
	}
}

// TestCommissioningWhoseConfirmationIsLost: the device takes the fabric and its
// answer does not arrive. Pair says so, and the node stays to be resumed.
func TestCommissioningWhoseConfirmationIsLost(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	err := p.pair(c, controller.WithCommissioningEdit(controller.PairOptions{}, func(o *controller.CommissioningOptions) {
		o.BeforeComplete = func(context.Context, commissioner.Result) error {
			from := p.dev.Addr()
			p.site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.From.IP.Equal(from.IP) || d.From.Port != from.Port })
			return nil
		}
	}))
	p.site.Net().Filter(nil)
	var ue *commissioner.UnconfirmedError
	if !errors.As(err, &ue) || p.fabrics() != 1 {
		t.Fatalf("Pair = %v, %d fabrics on the device; want an UnconfirmedError and ours", err, p.fabrics())
	}
	n := p.unfinished(c)
	if a, _ := n.PeerAddress(); a != ue.Address {
		t.Fatalf("the node is at %v, the error names %v", a, ue.Address)
	}
	p.must(func(ctx context.Context) error {
		return c.Registry().ResumeCommissioning(ctx, n, client.ResumeOptions{})
	})
	p.ordinary(n)
}

// TestCommissioningTheDeviceHasNoFailSafeFor: the device answers that no fail-safe
// is armed, here because it was told of the end before. Pair does not know which
// end it was, and the node stays. The resume asks on a session of its own: one from
// before says nothing of a device that is taking the fabric back.
func TestCommissioningTheDeviceHasNoFailSafeFor(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	err := p.pair(c, controller.WithCommissioningEdit(controller.PairOptions{}, func(o *controller.CommissioningOptions) {
		o.BeforeComplete = func(ctx context.Context, res commissioner.Result) error {
			told := contract.WithSubject(ctx, contract.Subject{
				AuthMode: datatype.AuthModeCASE, Fabric: res.FabricIndexOnPeer, NodeID: c.Fabric().RootNodeID,
			})
			_, err := p.dev.Node().Root().GeneralCommissioning.MatterInvoke(told, gencomm.CmdCommissioningComplete, gencomm.CommissioningCompleteRequest{})
			return err
		}
	}))
	var ue *commissioner.UnconfirmedError
	var gc *commissioner.GeneralCommissioningError
	if !errors.As(err, &ue) || !errors.As(err, &gc) || gc.Code != gencomm.CommissioningErrorNoFailSafe || p.fabrics() != 1 {
		t.Fatalf("Pair = %v, %d fabrics on the device; want an UnconfirmedError around NoFailSafe, and ours", err, p.fabrics())
	}
	n := p.unfinished(c)
	dev := c.Peers().Get(ue.Address)
	if dev == nil || dev.HasSession() {
		t.Fatalf("the peer %v holds a session of the commissioning", ue.Address)
	}
	p.must(func(ctx context.Context) error { _, err := dev.Connect(ctx, peer.ConnectOptions{}); return err })
	former := dev.NewestSession()
	p.must(func(ctx context.Context) error {
		return c.Registry().ResumeCommissioning(ctx, n, client.ResumeOptions{})
	})
	if slices.Contains(dev.Sessions(), former) {
		t.Error("the resume asked on a session from before it")
	}
	p.ordinary(n)
}

// TestCommissioningAgainReplacesAnUnfinishedOne: a device that never heard the
// end of its commissioning rolls back, and pairing it again on the same
// controller commissions the node that stood unfinished, under the same id.
func TestCommissioningAgainReplacesAnUnfinishedOne(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	const id = datatype.NodeID(0x4321)
	err := p.pair(c, controller.WithCommissioningEdit(controller.PairOptions{NodeID: id}, func(o *controller.CommissioningOptions) {
		o.BeforeComplete = func(context.Context, commissioner.Result) error {
			to := p.dev.Addr()
			p.site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.To.IP.Equal(to.IP) || d.To.Port != to.Port })
			return nil
		}
	}))
	p.site.Net().Filter(nil)
	var ue *commissioner.UnconfirmedError
	if !errors.As(err, &ue) {
		t.Fatalf("Pair = %v, want an UnconfirmedError", err)
	}
	n := p.unfinished(c)
	// The fail-safe's time takes many steps of the clock, slow under load.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := p.site.Eventually(ctx, "the device rolls the fabric back", func() bool { return p.fabrics() == 0 }); err != nil {
		t.Fatal(err)
	}
	if err := p.dev.OpenWindow(t.Context(), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	rec := n.Record()
	err = p.run(func(ctx context.Context) error {
		return c.Registry().Commission(ctx, n, client.CommissionOptions{Options: controller.CommissioningOptions{
			NodeID: id, Passcode: p.dev.Passcode(), OnAttestationFailure: attestation.Policy{On: attestation.Accept},
		}})
	})
	if err != nil {
		t.Fatalf("Commission of the node at %v = %v", rec.Addresses, err)
	}
	p.ordinary(n)
	if len(c.Nodes()) != 1 {
		t.Errorf("%d nodes, want one", len(c.Nodes()))
	}
}

// fullStore refuses every save while full is set.
type fullStore struct {
	client.Store
	full atomic.Bool
}

func (s *fullStore) SaveEntries(ctx context.Context, id string, entries map[store.SettingKey]map[uint32][]byte) error {
	if s.full.Load() {
		return errors.New("simulated: the disk is full")
	}
	return s.Store.SaveEntries(ctx, id, entries)
}

// TestPairOnAFullDisk: a store that does not take the note of a commissioning
// ends it before the device is told, so the device is not on a fabric whose
// controller would forget it, and it can be paired once there is room.
func TestPairOnAFullDisk(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	st := &fullStore{}
	controllerseam.EditRegistry(&p.cfg, func(rc *client.RegistryConfig) {
		st.Store = rc.Store
		rc.Store = st
	})
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	st.full.Store(true)
	if err := p.pair(c, controller.PairOptions{}); !errors.Is(err, client.ErrNotPersisted) {
		t.Fatalf("Pair = %v, want ErrNotPersisted", err)
	}
	if p.fabrics() != 0 || len(c.Nodes()) != 0 {
		t.Fatalf("%d fabrics on the device, %d nodes; want none", p.fabrics(), len(c.Nodes()))
	}
	st.full.Store(false)
	if err := p.pair(c, controller.PairOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(c.UnfinishedCommissionings()) != 0 || len(c.Nodes()) != 1 {
		t.Fatal("the node is not paired")
	}
}
