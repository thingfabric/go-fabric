// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	eemdef "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// gapCluster is the cluster of the value a test changes while the bridge
// re-wires.
const gapCluster = datatype.ClusterID(0xFFF1)

// gapValue is the host's value behind a server, with the listeners registered
// on it.
type gapValue struct {
	mu        sync.Mutex
	value     uint8
	next      int
	listeners map[int]func()
	// onRegister and onDetach run, without the lock, before a registration
	// takes effect and after one ended.
	onRegister, onDetach func()
}

// set changes the value and tells the listeners registered at that moment.
func (g *gapValue) set(v uint8) {
	g.mu.Lock()
	g.value = v
	told := make([]func(), 0, len(g.listeners))
	for _, fn := range g.listeners {
		told = append(told, fn)
	}
	g.mu.Unlock()
	for _, fn := range told {
		fn()
	}
}

func (g *gapValue) listen(fn func()) func() {
	g.mu.Lock()
	hook := g.onRegister
	g.mu.Unlock()
	if hook != nil {
		hook()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.listeners == nil {
		g.listeners = map[int]func(){}
	}
	id := g.next
	g.next++
	g.listeners[id] = fn
	return func() {
		g.mu.Lock()
		delete(g.listeners, id)
		hook := g.onDetach
		g.mu.Unlock()
		if hook != nil {
			hook()
		}
	}
}

// hooks sets what runs at a registration and at a detach.
func (g *gapValue) hooks(onRegister, onDetach func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onRegister, g.onDetach = onRegister, onDetach
}

// gapServer serves the value as attribute 0 of gapCluster.
type gapServer struct{ *gapValue }

func (s gapServer) MatterRead(_ context.Context, attr datatype.AttributeID) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, attr == 0
}

func (gapServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, errors.ErrUnsupported
}

func (gapServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, errors.ErrUnsupported
}

func (gapServer) MatterDescribe() contract.ClusterDescription { return gapDescription }

var gapDescription = func() contract.ClusterDescription {
	d := paritytest.Describe(gapCluster, 0)
	d.Reportable = []datatype.AttributeID{0}
	return d
}()

// gapNotifyingServer tells that its value changed.
type gapNotifyingServer struct{ gapServer }

func (s gapNotifyingServer) OnMatterValueChanged(cb func(context.Context)) func() {
	return s.listen(func() { cb(context.Background()) })
}

// gapNamingServer names the attribute that changed.
type gapNamingServer struct {
	gapServer
	// built tells two servers over the same value apart: a host may build its
	// servers anew for every assembly.
	built *int
}

func (s gapNamingServer) OnAttributeChange(cb func(context.Context, contract.Change)) func() {
	return s.listen(func() {
		cb(context.Background(), contract.Change{Attributes: []datatype.AttributeID{0}, Origin: contract.OriginHostSet})
	})
}

// gapVersionedServer keeps its DataVersion itself, as a persistent root server
// does.
type gapVersionedServer struct {
	gapNotifyingServer
	version *contract.DataVersionTracker
}

func (s gapVersionedServer) MatterDataVersion() datatype.DataVersion { return s.version.Current() }

// gapSource is an endpoint source with its servers; it notifies itself when
// its value is set.
type gapSource struct{ servers []contract.ClusterServer }

func (gapSource) MatterDeviceType() datatype.DeviceTypeID { return 0x0073 }

func (s gapSource) MatterClusterServers() []contract.ClusterServer { return s.servers }

type gapNotifyingSource struct {
	gapSource
	*gapValue
}

func (s gapNotifyingSource) OnMatterValueChanged(cb func(context.Context)) func() {
	return s.listen(func() { cb(context.Background()) })
}

// gapRig is a started bridge with a subscription to everything, whose reports
// the test takes by ticking the manager.
type gapRig struct {
	b    *Bridge
	mgr  *subscription.Manager
	mu   sync.Mutex
	seen []im.ConcreteAttributePath
}

func newGapRig(t *testing.T, root []contract.ClusterServer, sources func() []contract.EndpointSource) *gapRig {
	t.Helper()
	asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	snap := func(ctx context.Context) (*endpoint.Topology, error) {
		devices := sources()
		specs := make([]endpoint.Spec, 0, len(devices))
		for i, src := range devices {
			specs = append(specs, endpoint.Spec{StableKey: endpoint.StringKey(fmt.Sprint("d", i)), DeviceType: src.MatterDeviceType(), FriendlyName: "Device", Source: src})
		}
		return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: specs}})
	}
	r := &gapRig{}
	r.b = startOn(t, newTestNet(), snap, nil, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, func(b *Bridge) {
		if len(root) > 0 {
			if err := b.AttachRootClusters(root); err != nil {
				t.Fatal(err)
			}
		}
	})
	r.mgr = newSpiedManager(subscription.Config{Version: versiontest.Profile()}, func(_ context.Context, _ *subscription.Subscription, paths []im.ConcreteAttributePath) {
		r.mu.Lock()
		r.seen = append(r.seen, paths...)
		r.mu.Unlock()
	}, nil)
	attachSpied(r.b, r.mgr)
	sub, err := r.mgr.Subscribe(subscription.SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 0x10, SessionID: 1, MaxIntervalCeiling: 3600,
		AttributePaths: []im.ConcreteAttributePath{{HasCluster: true, Cluster: gapCluster}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sub.EndPriming(time.Now())
	return r
}

// endpointOf is the topology's endpoint id, as the bridge serves it now.
func (r *gapRig) endpointOf(id datatype.EndpointNumber) *endpoint.Endpoint {
	return r.b.Topology().FindByID(id)
}

// reported counts the reports of each endpoint's value since the last call.
func (r *gapRig) reported(t *testing.T) map[datatype.EndpointNumber]int {
	t.Helper()
	subscriptionseam.Of(r.mgr).Tick(t.Context(), time.Now().Add(time.Hour))
	r.mu.Lock()
	defer r.mu.Unlock()
	n := map[datatype.EndpointNumber]int{}
	for _, p := range r.seen {
		if p.Cluster == gapCluster && p.Attribute == 0 {
			n[p.Endpoint]++
		}
	}
	r.seen = nil
	return n
}

// reports is [gapRig.reported] of one endpoint.
func (r *gapRig) reports(t *testing.T, id datatype.EndpointNumber) int {
	t.Helper()
	return r.reported(t)[id]
}

func (r *gapRig) reassemble(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := r.b.Reassemble(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestChangeDuringAReassemblyReachesItsSubscriber: a value that changes while
// the bridge has its listeners off — from inside another endpoint's
// unsubscribe, another endpoint's registration, or the registration of the
// value's own listener — is reported, and its cluster's DataVersion advances,
// whichever way the server tells its changes. The reassembly after it reports
// nothing more.
func TestChangeDuringAReassemblyReachesItsSubscriber(t *testing.T) {
	t.Parallel()
	type device struct {
		value   *gapValue
		root    contract.ClusterServer
		source  func() contract.EndpointSource
		version func(*gapRig, datatype.EndpointNumber) datatype.DataVersion
	}
	held := func(r *gapRig, id datatype.EndpointNumber) datatype.DataVersion {
		return r.endpointOf(id).ClusterDataVersion(gapCluster)
	}
	devices := map[string]func() device{
		"a notifying source": func() device {
			v := &gapValue{}
			return device{value: v, version: held, source: func() contract.EndpointSource {
				return gapNotifyingSource{gapSource{[]contract.ClusterServer{gapServer{v}}}, v}
			}}
		},
		"a notifying server": func() device {
			v := &gapValue{}
			return device{value: v, version: held, source: func() contract.EndpointSource {
				return gapSource{[]contract.ClusterServer{gapNotifyingServer{gapServer{v}}}}
			}}
		},
		"a server that names what changed": func() device {
			v := &gapValue{}
			return device{value: v, version: held, source: func() contract.EndpointSource {
				return gapSource{[]contract.ClusterServer{gapNamingServer{gapServer: gapServer{v}}}}
			}}
		},
		"a notifying source of a server that names what changed": func() device {
			v := &gapValue{}
			return device{value: v, version: held, source: func() contract.EndpointSource {
				return gapNotifyingSource{gapSource{[]contract.ClusterServer{gapNamingServer{gapServer: gapServer{v}}}}, v}
			}}
		},
		"a server built anew that names what changed": func() device {
			v := &gapValue{}
			return device{value: v, version: held, source: func() contract.EndpointSource {
				return gapSource{[]contract.ClusterServer{gapNamingServer{gapServer: gapServer{v}, built: new(int)}}}
			}}
		},
		"a notifying root server": func() device {
			v := &gapValue{}
			return device{value: v, version: held, root: gapNotifyingServer{gapServer{v}}}
		},
		"a naming root server": func() device {
			v := &gapValue{}
			return device{value: v, version: held, root: gapNamingServer{gapServer: gapServer{v}}}
		},
		"a root server with its own version": func() device {
			v, tracker := &gapValue{}, &contract.DataVersionTracker{}
			return device{
				value: v, root: gapVersionedServer{gapNotifyingServer{gapServer{v}}, tracker},
				// It advances the version itself, with the change.
				version: func(*gapRig, datatype.EndpointNumber) datatype.DataVersion { return tracker.Bump() },
			}
		},
	}
	moments := map[string]func(first, last, own *gapValue, change func()){
		"another endpoint's unsubscribe":  func(_, last, _ *gapValue, change func()) { last.hooks(nil, change) },
		"another endpoint's registration": func(first, _, _ *gapValue, change func()) { first.hooks(change, nil) },
		"the value's own registration":    func(_, _, own *gapValue, change func()) { own.hooks(change, nil) },
	}
	for name, build := range devices {
		for when, arm := range moments {
			t.Run(name+", in "+when, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					dev := build()
					// One bystander is wired before the device, one after it.
					first, last := &gapValue{}, &gapValue{}
					bystander := func(v *gapValue) contract.EndpointSource {
						return gapNotifyingSource{gapSource{[]contract.ClusterServer{gapServer{v}}}, v}
					}
					r := newGapRig(t, rootOf(dev.root), func() []contract.EndpointSource {
						out := []contract.EndpointSource{bystander(first)}
						if dev.source != nil {
							out = append(out, dev.source())
						}
						return append(out, bystander(last))
					})
					id := datatype.EndpointNumber(0)
					if dev.source != nil {
						id = r.b.Topology().Bridged()[1].ID
					}
					r.reports(t, id)

					dev.value.set(1)
					if got := r.reports(t, id); got != 1 {
						t.Fatalf("a change with no reassembly was reported %d times, want once: the rig does not hear the device", got)
					}
					before := dev.version(r, id)
					var once sync.Once
					arm(first, last, dev.value, func() { once.Do(func() { dev.value.set(2) }) })
					r.reassemble(t)
					// A listener that stayed was not registered again: the change
					// comes right after.
					once.Do(func() { dev.value.set(2) })
					if got := r.reports(t, id); got != 1 {
						t.Errorf("the change during the reassembly was reported %d times, want once", got)
					}
					if dev.version(r, id) == before {
						t.Errorf("the change during the reassembly left the DataVersion at %d", before)
					}
					after := held(r, id)
					r.reassemble(t)
					if got := r.reports(t, id); got != 0 {
						t.Errorf("a reassembly with nothing changed reported the value %d times", got)
					}
					if got := held(r, id); got != after {
						t.Errorf("a reassembly with nothing changed moved the DataVersion %d → %d", after, got)
					}
				})
			})
		}
	}
}

// rootOf is the root's server set with srv, none without one.
func rootOf(srv contract.ClusterServer) []contract.ClusterServer {
	if srv == nil {
		return nil
	}
	return []contract.ClusterServer{srv}
}

// TestChangesBesideReassembliesAllReachTheSubscriber: values that change from
// another goroutine while the bridge reassembles again and again are each
// reported; the last report of every round is not older than its last change.
func TestChangesBesideReassembliesAllReachTheSubscriber(t *testing.T) {
	t.Parallel()
	const devices, rounds = 12, 60
	values := make([]*gapValue, devices)
	for i := range values {
		values[i] = &gapValue{}
	}
	r := newGapRig(t, nil, func() []contract.EndpointSource {
		out := make([]contract.EndpointSource, 0, devices)
		for i, v := range values {
			if i%2 == 0 {
				out = append(out, gapNotifyingSource{gapSource{[]contract.ClusterServer{gapServer{v}}}, v})
			} else {
				out = append(out, gapSource{[]contract.ClusterServer{gapNamingServer{gapServer: gapServer{v}}}})
			}
		}
		return out
	})
	target := r.b.Topology().Bridged()
	lost := 0
	for round := range rounds {
		before := make([]datatype.DataVersion, devices)
		for i, ep := range target {
			before[i] = ep.ClusterDataVersion(gapCluster)
		}
		r.reports(t, 0)
		var wg sync.WaitGroup
		for i, v := range values {
			wg.Go(func() {
				for range i * 4 {
					runtime.Gosched()
				}
				v.set(uint8(round + 1))
			})
		}
		r.reassemble(t)
		wg.Wait()
		told := r.reported(t)
		for i, ep := range target {
			if told[ep.ID] == 0 || ep.ClusterDataVersion(gapCluster) == before[i] {
				lost++
			}
		}
	}
	if lost != 0 {
		t.Errorf("%d of %d changes beside a reassembly were not reported", lost, rounds*devices)
	}
}

// pressedButton is a momentary switch whose listeners are all told of a press.
type pressedButton struct {
	pressSource
	mu    sync.Mutex
	next  int
	hooks map[int]contract.SwitchEventEmitter
}

func (p *pressedButton) WireMatterSwitchHandler(e contract.SwitchEventEmitter) func() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hooks == nil {
		p.hooks = map[int]contract.SwitchEventEmitter{}
	}
	id := p.next
	p.next++
	p.hooks[id] = e
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.hooks, id)
	}
}

func (p *pressedButton) press(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	hooks := make([]contract.SwitchEventEmitter, 0, len(p.hooks))
	for _, e := range p.hooks {
		hooks = append(hooks, e)
	}
	p.mu.Unlock()
	for _, e := range hooks {
		if err := e.FireInitialPress(context.Background(), 1); err != nil {
			t.Error(err)
		}
		if err := e.FireShortRelease(context.Background(), 1); err != nil {
			t.Error(err)
		}
	}
}

// wiredLast is a second button whose wiring runs a hook: the buttons wired
// before it have both their hooks then, the served topology's and the next
// one's.
type wiredLast struct {
	pressSource
	hook func()
}

func (p *wiredLast) WireMatterSwitchHandler(contract.SwitchEventEmitter) func() {
	if p.hook != nil {
		p.hook()
	}
	return func() {
		if p.hook != nil {
			p.hook()
		}
	}
}

// TestPressDuringAReassemblyIsReportedOnce: a button pressed while the next
// topology's hooks are wired beside the served one's, and one pressed while the
// served one's are taken off, each make one pair of events.
func TestPressDuringAReassemblyIsReportedOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		button, last := &pressedButton{}, &wiredLast{}
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{
				{StableKey: endpoint.StringKey("button"), DeviceType: 0x000F, FriendlyName: "Button", Measurement: button},
				{StableKey: endpoint.StringKey("last"), DeviceType: 0x000F, FriendlyName: "Last", Measurement: last},
			}}})
		}
		b := startOn(t, newTestNet(), snap, nil, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		id := b.Topology().Bridged()[0].ID
		events := spyBridgeEvents(t, b, id, switchClusterID)
		button.press(t)
		if got := events(); got != 2 {
			t.Fatalf("a press with no reassembly made %d events, want 2", got)
		}
		presses := 0
		last.hook = func() { presses++; button.press(t) }
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := b.Reassemble(ctx); err != nil {
			t.Fatal(err)
		}
		last.hook = nil
		if got := events(); presses != 2 || got != 2*presses {
			t.Errorf("%d presses during a reassembly made %d events, want %d", presses, got, 2*presses)
		}
	})
}

// TestEnergyReadingDuringAReassemblyIsToldAsAnEvent: a cumulative energy that
// changes while the meter's listeners are off emits its CumulativeEnergyMeasured,
// once.
func TestEnergyReadingDuringAReassemblyIsToldAsAnEvent(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		src := &fakeMeter{}
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		b := startOn(t, newTestNet(), func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
				StableKey: endpoint.StringKey("meter"), DeviceType: 0x0510, FriendlyName: "Meter", Measurement: src,
			}}}})
		}, nil, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		attachSpied(b, subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		events := spyBridgeEvents(t, b, b.Topology().Bridged()[0].ID, eemdef.ClusterID)
		src.set(10)
		if got := events(); got != 1 {
			t.Fatalf("a reading with no reassembly made %d events, want 1", got)
		}
		src.mu.Lock()
		src.energy = 20 // the notification fell into the gap
		src.mu.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		for _, want := range []int{1, 0} {
			if err := b.Reassemble(ctx); err != nil {
				t.Fatal(err)
			}
			if got := events(); got != want {
				t.Errorf("a reassembly made %d energy events, want %d", got, want)
			}
		}
	})
}

// spyBridgeEvents counts the events of cluster on endpoint id in b's log since
// the last call.
func spyBridgeEvents(t *testing.T, b *Bridge, id datatype.EndpointNumber, cluster datatype.ClusterID) func() int {
	t.Helper()
	var last datatype.EventNumber
	return func() int {
		n := 0
		for _, ev := range b.EventLog().Query(id, cluster, datatype.EventID(0xFFFFFFFF), 0) {
			if ev.Number > last {
				last = ev.Number
				n++
			}
		}
		return n
	}
}

// BenchmarkRewireListeners is the cost of one re-wiring of a bridge's value
// listeners, which every change of the device set pays, by the number of
// endpoints: it grows with them, not with their square.
func BenchmarkRewireListeners(b *testing.B) {
	for _, n := range []int{30, 300} {
		b.Run(fmt.Sprint(n, " endpoints"), func(b *testing.B) {
			asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
			if err != nil {
				b.Fatal(err)
			}
			specs := make([]endpoint.Spec, n)
			for i := range specs {
				v := &gapValue{}
				var src contract.EndpointSource = gapSource{[]contract.ClusterServer{gapNamingServer{gapServer: gapServer{v}}}}
				if i%2 == 0 {
					src = gapNotifyingSource{gapSource{[]contract.ClusterServer{gapServer{v}}}, v}
				}
				specs[i] = endpoint.Spec{StableKey: endpoint.StringKey(fmt.Sprint("d", i)), DeviceType: 0x0073, FriendlyName: "Device", Source: src}
			}
			topo, err := asm.Assemble(b.Context(), []endpoint.Snapshot{{Scope: "s", Endpoints: specs}})
			if err != nil {
				b.Fatal(err)
			}
			br, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, slog.New(slog.DiscardHandler))
			if err != nil {
				b.Fatal(err)
			}
			br.mu.Lock()
			br.topology, br.subManager = topo, subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
			br.mu.Unlock()
			for b.Loop() {
				br.rewireMeasurementListeners()
			}
		})
	}
}

// movingSwitch is a switch whose positions reach every input it was given.
type movingSwitch struct {
	positionSource
	mu    sync.Mutex
	sinks []contract.SwitchPositionSink
}

func (p *movingSwitch) WireMatterSwitchPositions(sink contract.SwitchPositionSink) func() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sinks = append(p.sinks, sink)
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.sinks = slices.DeleteFunc(p.sinks, func(s contract.SwitchPositionSink) bool { return s == sink })
	}
}

func (p *movingSwitch) move(t *testing.T, position uint8) {
	t.Helper()
	p.mu.Lock()
	sinks := slices.Clone(p.sinks)
	p.mu.Unlock()
	if len(sinks) == 0 {
		t.Error("the switch moves with no input wired")
	}
	for _, s := range sinks {
		if err := s.SetCurrentPosition(context.Background(), position); err != nil {
			t.Error(err)
		}
	}
}

// TestPositionsDuringAReassemblyMakeOnePress: a switch that reports positions is
// pressed while both topologies' inputs are wired and released after the
// reassembly: one InitialPress, one ShortRelease.
func TestPositionsDuringAReassemblyMakeOnePress(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		button, last := &movingSwitch{}, &wiredLast{}
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{
				{StableKey: endpoint.StringKey("button"), DeviceType: 0x000F, FriendlyName: "Button", Measurement: button},
				{StableKey: endpoint.StringKey("last"), DeviceType: 0x000F, FriendlyName: "Last", Measurement: last},
			}}})
		}
		b := startOn(t, newTestNet(), snap, nil, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		events := spyBridgeEvents(t, b, b.Topology().Bridged()[0].ID, switchClusterID)
		var once sync.Once
		last.hook = func() { once.Do(func() { button.move(t, 1) }) }
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := b.Reassemble(ctx); err != nil {
			t.Fatal(err)
		}
		if got := events(); got != 1 {
			t.Errorf("a press during a reassembly made %d events, want the InitialPress", got)
		}
		button.move(t, 0)
		if got := events(); got != 1 {
			t.Errorf("the release after it made %d events, want the ShortRelease", got)
		}
	})
}
