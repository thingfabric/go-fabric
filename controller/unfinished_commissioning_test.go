// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/commissionbound"
	"thingfabric.dev/go-fabric/internal/controllerseam"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/mrp"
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
	if err := p.pair(c, controller.PairOptions{}); !errors.Is(err, client.ErrStoreRefused) || errors.Is(err, client.ErrNotPersisted) {
		t.Fatalf("Pair = %v, want ErrStoreRefused alone", err)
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

// silencedAtTheEnd has the device hear nothing from the moment
// CommissioningComplete goes out.
func (p *cutPairing) silencedAtTheEnd() controller.PairOptions {
	to := p.dev.Addr()
	return controller.PairOptions{Progress: func(_ context.Context, s controller.PairingStep) {
		if s.Phase == controller.PairingUncancelable {
			p.site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.To.IP.Equal(to.IP) || d.To.Port != to.Port })
		}
	}}
}

// rolledBack is the unfinished node of a pairing whose device was not told and
// whose fail-safe took the fabric back.
func (p *cutPairing) rolledBack(c *controller.Controller) *client.Node {
	p.t.Helper()
	var ue *commissioner.UnconfirmedError
	if err := p.pair(c, p.silencedAtTheEnd()); !errors.As(err, &ue) {
		p.t.Fatalf("Pair = %v, want an UnconfirmedError", err)
	}
	p.site.Net().Filter(nil)
	n := p.unfinished(c)
	// The fail-safe's time takes many steps of the clock, slow under load.
	ctx, cancel := context.WithTimeout(p.t.Context(), 2*time.Minute)
	defer cancel()
	if err := p.site.Eventually(ctx, "the device rolls the fabric back", func() bool { return p.fabrics() == 0 }); err != nil {
		p.t.Fatal(err)
	}
	return n
}

// TestPairOnAFullDiskOverAnUnfinishedNode: pairing the device of an unfinished
// node again on a full store returns that node, which counts as commissioned.
// The error says that nothing was done.
func TestPairOnAFullDiskOverAnUnfinishedNode(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	st := &fullStore{}
	controllerseam.EditRegistry(&p.cfg, func(rc *client.RegistryConfig) {
		st.Store = rc.Store
		rc.Store = st
	})
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	n := p.rolledBack(c)
	if err := p.dev.OpenWindow(t.Context(), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	st.full.Store(true)
	err := p.pair(c, controller.PairOptions{})
	st.full.Store(false)
	if !errors.Is(err, client.ErrStoreRefused) || errors.Is(err, client.ErrNotPersisted) {
		t.Errorf("Pair = %v, want ErrStoreRefused alone", err)
	}
	if got := p.unfinished(c); got != n || p.fabrics() != 0 {
		t.Errorf("node %v, %d fabrics on the device; want the node as it was and none", got, p.fabrics())
	}
}

// TestPairOnADatabaseWithoutWrites: a database that takes no write at all
// refuses the certificate authority's counter first. The error is the one of a
// refused note, and the device is on no fabric.
func TestPairOnADatabaseWithoutWrites(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	p.cfg.DB.SetMaxOpenConns(1)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	query := func(q string) {
		if _, err := p.cfg.DB.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	query("PRAGMA query_only=ON")
	err := p.pair(c, controller.PairOptions{})
	query("PRAGMA query_only=OFF")
	if !errors.Is(err, client.ErrStoreRefused) || errors.Is(err, client.ErrNotPersisted) || !errors.Is(err, ca.ErrCounterNotSaved) {
		t.Errorf("Pair = %v, want ErrStoreRefused for the counter", err)
	}
	if p.fabrics() != 0 || len(c.Nodes()) != 0 {
		t.Errorf("%d fabrics on the device, %d nodes; want none", p.fabrics(), len(c.Nodes()))
	}
	if err := p.pair(c, controller.PairOptions{}); err != nil {
		t.Error(err)
	}
}

// closedAt runs op and closes c once at is done. It returns how long Close
// took on the site's clock, and op's error.
func (p *cutPairing) closedAt(c *controller.Controller, at <-chan struct{}, op func(ctx context.Context) error) (took time.Duration, ended error) {
	p.t.Helper()
	done := make(chan struct{})
	p.must(func(ctx context.Context) error {
		go func() {
			defer close(done)
			ended = op(ctx)
		}()
		select {
		case <-at:
		case <-done:
			return fmt.Errorf("the operation ended before the controller was closed: %w", ended)
		}
		began := p.cfg.Clock.Now()
		err := c.Close(ctx)
		took = p.cfg.Clock.Now().Sub(began)
		<-done
		return err
	})
	return took, ended
}

// pairClosedAt is closedAt for a Pair with o.
func (p *cutPairing) pairClosedAt(c *controller.Controller, o controller.PairOptions, at <-chan struct{}) (took time.Duration, paired error) {
	p.t.Helper()
	o.OnAttestationFailure = attestation.Policy{On: attestation.Accept}
	code := manualCode(p.t, p.dev)
	return p.closedAt(c, at, func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(code), o)
		return err
	})
}

// TestCloseEndsTheWaitForASilentDevice: the controller's close does not wait
// for a device that leaves CommissioningComplete unanswered. The node stays
// noted, so the next start names it and finishes it with the device.
func TestCloseEndsTheWaitForASilentDevice(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	waits := make(chan struct{})
	told := atomic.Int32{}
	c.Registry().OnNodeCommissioningUnfinished(func(context.Context, *client.Node) { told.Add(1) })
	from := p.dev.Addr()
	// The device hears the command, and its answer does not arrive.
	p.dev.Node().Root().GeneralCommissioning.OnCommissioningComplete(func(context.Context, datatype.FabricIndex) {
		p.site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.From.IP.Equal(from.IP) || d.From.Port != from.Port })
		close(waits)
	})
	took, err := p.pairClosedAt(c, controller.PairOptions{}, waits)
	var ue *commissioner.UnconfirmedError
	if !errors.As(err, &ue) || !errors.Is(err, client.ErrClosed) {
		t.Errorf("Pair = %v, want an UnconfirmedError and ErrClosed", err)
	}
	if took > 5*time.Second {
		t.Errorf("Close took %v", took)
	}
	if told.Load() != 1 {
		t.Errorf("the observer was told %d times, want once", told.Load())
	}
	p.site.Net().Filter(nil)
	p.reopen()
	c = p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	n := p.unfinished(c)

	// The same for a resume whose command the device leaves unanswered.
	waits = make(chan struct{})
	to := p.dev.Addr()
	took, err = p.closedAt(c, waits, func(ctx context.Context) error {
		return c.Registry().ResumeCommissioning(ctx, n, client.ResumeOptions{Progress: func(_ context.Context, s commissioner.Step) {
			if s.Phase == commissioner.StepUncancelable {
				p.site.Net().Filter(func(d fabrictest.Datagram) bool {
					if !d.To.IP.Equal(to.IP) || d.To.Port != to.Port {
						return true
					}
					select {
					case <-waits:
					default:
						close(waits)
					}
					return false
				})
			}
		}})
	})
	if !errors.Is(err, client.ErrClosed) || took > 5*time.Second {
		t.Errorf("ResumeCommissioning = %v, Close took %v; want ErrClosed at once", err, took)
	}
	p.site.Net().Filter(nil)
	p.reopen()
	c = p.open()
	n = p.unfinished(c)
	p.must(func(ctx context.Context) error {
		return c.Registry().ResumeCommissioning(ctx, n, client.ResumeOptions{})
	})
	p.ordinary(n)
}

// TestCertificateUpdateOnADatabaseWithoutWrites: an update whose certificate is
// not issued, as the authority's counter cannot be saved, says that nothing was
// done, and the node keeps its certificate.
func TestCertificateUpdateOnADatabaseWithoutWrites(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	p.cfg.DB.SetMaxOpenConns(1)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	if err := p.pair(c, controller.PairOptions{}); err != nil {
		t.Fatal(err)
	}
	n := c.Nodes()[0]
	query := func(q string) {
		if _, err := p.cfg.DB.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	update := func() error {
		return p.run(func(ctx context.Context) error {
			return c.Registry().UpdateOperationalCertificate(ctx, n, client.CertificateUpdateOptions{})
		})
	}
	query("PRAGMA query_only=ON")
	err := update()
	query("PRAGMA query_only=OFF")
	if !errors.Is(err, client.ErrStoreRefused) || errors.Is(err, client.ErrNotPersisted) {
		t.Errorf("UpdateOperationalCertificate = %v, want ErrStoreRefused alone", err)
	}
	p.ordinary(n)
	if err := update(); err != nil {
		t.Errorf("once there is room: %v", err)
	}
}

// reopen gives the next open a socket of its own on the same database.
func (p *cutPairing) reopen() {
	db := p.cfg.DB
	p.cfg = p.site.ControllerConfig(fabrictest.ControllerOptions{})
	p.cfg.DB = db
}

// TestCloseLetsAConfirmedCommissioningBeStored: a close that comes right after
// the device's answer leaves a commissioned node, not an unfinished one.
func TestCloseLetsAConfirmedCommissioningBeStored(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	closing := make(chan struct{})
	reg := c.Registry()
	_, err := p.pairClosedAt(c, controller.PairOptions{Progress: func(ctx context.Context, s controller.PairingStep) {
		if s.Name != commissioner.StepComplete || s.Phase != controller.PairingSucceeded {
			return
		}
		close(closing)
		for !errors.Is(reg.ResumeCommissioning(ctx, reg.Nodes()[0], client.ResumeOptions{}), client.ErrClosed) {
			runtime.Gosched()
		}
	}}, closing)
	if !errors.Is(err, client.ErrClosed) || errors.Is(err, client.ErrNotPersisted) {
		t.Errorf("Pair = %v, want ErrClosed of the node's start alone", err)
	}
	p.reopen()
	c = p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	if len(c.Nodes()) != 1 || len(c.UnfinishedCommissionings()) != 0 {
		t.Fatalf("%d nodes, %d unfinished; want one commissioned", len(c.Nodes()), len(c.UnfinishedCommissionings()))
	}
	p.ordinary(c.Nodes()[0])
}

// TestACancelDoesNotEndTheWaitForTheAnswer: the caller's cancel, other than the
// controller's close, leaves the wait for the device's answer alone.
func TestACancelDoesNotEndTheWaitForTheAnswer(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	code := manualCode(t, p.dev)
	p.must(func(ctx context.Context) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		_, err := c.Pair(ctx, controller.ByCode(code), controller.PairOptions{
			OnAttestationFailure: attestation.Policy{On: attestation.Accept},
			Progress: func(_ context.Context, s controller.PairingStep) {
				if s.Phase == controller.PairingUncancelable {
					cancel()
				}
			},
		})
		return err
	})
	p.ordinary(c.Nodes()[0])
}

// TestUnfinishedCommissioningsLeaveOutARunningOne: the list names what the host
// has to settle, so a node is on it once its commissioning ended without the
// device's answer, and the observer hears of it then.
func TestUnfinishedCommissioningsLeaveOutARunningOne(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	var told []*client.Node
	c.Registry().OnNodeCommissioningUnfinished(func(_ context.Context, n *client.Node) {
		if !slices.Contains(c.UnfinishedCommissionings(), n) {
			t.Error("the observer runs before the node is listed")
		}
		told = append(told, n)
	})
	silenced := p.silencedAtTheEnd()
	running := -1
	err := p.pair(c, controller.PairOptions{Progress: func(ctx context.Context, s controller.PairingStep) {
		silenced.Progress(ctx, s)
		if s.Phase == controller.PairingUncancelable {
			running = len(c.UnfinishedCommissionings())
			if n := c.Nodes()[0]; !n.CommissioningUnfinished() {
				t.Error("the node does not say that the device's answer is not known")
			}
		}
	}})
	p.site.Net().Filter(nil)
	var ue *commissioner.UnconfirmedError
	if !errors.As(err, &ue) || running != 0 {
		t.Errorf("Pair = %v, %d unfinished while it ran; want an UnconfirmedError and none", err, running)
	}
	if n := p.unfinished(c); len(told) != 1 || told[0] != n {
		t.Errorf("the observer was told of %v, want %v once", told, n)
	}
}

// TestResumeNamesTheDevicesRefusal: a device that answers without our fabric
// is told from one that is off by the error of the resume.
func TestResumeNamesTheDevicesRefusal(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	n := p.rolledBack(c)
	resume := func() error {
		return p.run(func(ctx context.Context) error {
			return c.Registry().ResumeCommissioning(ctx, n, client.ResumeOptions{})
		})
	}
	var refused *exchange.StatusReportError
	var unreachable *peer.UnreachableError
	err := resume()
	if !errors.As(err, &unreachable) || !errors.As(err, &refused) || mrp.SecureChannelStatusCode(refused.Report.Protocol) != mrp.SecureChannelStatusNoSharedTrustRoots {
		t.Errorf("of a device without our fabric: %v, want its refusal beside an UnreachableError", err)
	}
	err = p.run(func(ctx context.Context) error {
		ctx, cancel := clock.WithTimeout(ctx, p.site.Clock(), 30*time.Second)
		defer cancel()
		return c.Registry().ResumeCommissioning(ctx, n, client.ResumeOptions{})
	})
	refused = nil
	if !errors.As(err, &refused) || !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("under a deadline: %v, want the context's error with the refusal", err)
	}
	refused = nil
	to := p.dev.Addr()
	p.site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.To.IP.Equal(to.IP) || d.To.Port != to.Port })
	err = resume()
	p.site.Net().Filter(nil)
	if !errors.As(err, &unreachable) || errors.As(err, &refused) {
		t.Errorf("of a device that is off: %v, want an UnreachableError alone", err)
	}
	if !n.CommissioningUnfinished() {
		t.Error("the node is not unfinished any more")
	}
}

// TestTheHostsContextHasNoLifetime: the contexts a commissioning hands to the host
// do not end a request the host makes with one when this controller closes.
func TestTheHostsContextHasNoLifetime(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	steps := 0
	if err := p.pair(c, controller.PairOptions{Progress: func(ctx context.Context, s controller.PairingStep) {
		steps++
		if _, life := commissionbound.TakeLifetime(ctx); life != nil {
			t.Errorf("%v %v: the context carries the registry's lifetime", s.Name, s.Phase)
		}
	}}); err != nil || steps == 0 {
		t.Errorf("Pair = %v after %d steps", err, steps)
	}
}
