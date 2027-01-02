// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	fancontroldef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// nvHeat is the kit Thermostat with heating and no Sink: the module holds
// its setpoints (device/held.go).
var nvHeat = nvCase{key: "thermo", build: nvDevice(device.NewThermostat, thermostatdef.Declare{Features: thermostatdef.FeatureHeating}), cluster: thermostatdef.ClusterID, attr: thermostatdef.AttrOccupiedHeatingSetpoint}

// nvRaise invokes SetpointRaiseLower(Heat, +1 °C) on ep.
func nvRaise(t *testing.T, n *node.Node, ep datatype.EndpointNumber) {
	t.Helper()
	res := endpoint.NewTopologyDispatcher(n.Bridge().Topology()).Invoke(t.Context(), contract.InternalSubject(), im.ConcreteCommandPath{Endpoint: ep, Cluster: thermostatdef.ClusterID, Command: thermostatdef.CmdSetpointRaiseLower}, thermostatdef.SetpointRaiseLowerRequest{Mode: thermostatdef.SetpointRaiseLowerModeHeat, Amount: 10})
	if res.Status != contract.StatusSuccess {
		t.Fatalf("SetpointRaiseLower: %v", res.Status)
	}
}

// nvStoredTLV is v as the persister stores it.
func nvStoredTLV(t *testing.T, v any) string {
	t.Helper()
	b, err := bridge.AttributeValueTLV(v)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// TestNonVolatileChangeSurvivesARestart: a nonvolatile attribute the
// module holds that changes by a command, a host's Set or a companion move
// is served after a restart as it was served before it.
func TestNonVolatileChangeSurvivesARestart(t *testing.T) {
	t.Parallel()
	heat := func(ep datatype.EndpointNumber) im.ConcreteAttributePath {
		return attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	}
	cool := func(ep datatype.EndpointNumber) im.ConcreteAttributePath {
		return attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedCoolingSetpoint)
	}
	auto := nvCase{key: "thermo", build: nvDevice(device.NewThermostat, thermostatdef.Declare{Features: thermostatdef.FeatureHeating | thermostatdef.FeatureCooling | thermostatdef.FeatureAutoMode})}
	cases := map[string]struct {
		tc     nvCase
		change func(t *testing.T, n *node.Node, ep datatype.EndpointNumber)
		paths  []func(datatype.EndpointNumber) im.ConcreteAttributePath
	}{
		"command": {tc: nvHeat, paths: []func(datatype.EndpointNumber) im.ConcreteAttributePath{heat}, change: func(t *testing.T, n *node.Node, ep datatype.EndpointNumber) {
			t.Helper()
			if st := dispatchWrite(t, n, heat(ep), int64(2100)); st != contract.StatusSuccess {
				t.Fatalf("write: %v", st)
			}
			nvRaise(t, n, ep)
		}},
		"host set": {tc: nvHeat, paths: []func(datatype.EndpointNumber) im.ConcreteAttributePath{heat}, change: func(t *testing.T, n *node.Node, ep datatype.EndpointNumber) {
			t.Helper()
			if st := dispatchWrite(t, n, heat(ep), int64(2100)); st != contract.StatusSuccess {
				t.Fatalf("write: %v", st)
			}
			srv := n.Bridge().Topology().FindByID(ep).Source.(*device.Device).Server(thermostatdef.ClusterID)
			if err := srv.(specserver.AttributeSetter).SetAttributes(context.Background(), specbase.Values{thermostatdef.AttrOccupiedHeatingSetpoint: int16(2250)}); err != nil {
				t.Fatal(err)
			}
		}},
		"companion": {tc: auto, paths: []func(datatype.EndpointNumber) im.ConcreteAttributePath{heat, cool}, change: func(t *testing.T, n *node.Node, ep datatype.EndpointNumber) {
			t.Helper()
			if st := dispatchWrite(t, n, heat(ep), int64(2300)); st != contract.StatusSuccess {
				t.Fatalf("write heat: %v", st)
			}
			if st := dispatchWrite(t, n, cool(ep), int64(2400)); st != contract.StatusSuccess {
				t.Fatalf("write cool: %v", st)
			}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := minimalConfig(nil)
			cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
			n, ep := nvRun(t, cfg, c.tc)
			c.change(t, n, ep)
			served := make([]string, len(c.paths))
			for i, p := range c.paths {
				served[i] = dispatchRead(t, n, p(ep))
			}
			if err := n.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
			again, ep := nvRun(t, cfg, c.tc)
			for i, p := range c.paths {
				if got := dispatchRead(t, again, p(ep)); got != served[i] {
					t.Errorf("attribute 0x%04x after the restart %s, served %s before it", p(ep).Attribute, got, served[i])
				}
			}
		})
	}
}

// TestNonVolatileRejoinKeepsTheServedValue: a Device the host removes and
// adds again keeps what it served, also after a controller's write that a
// command then moved on.
func TestNonVolatileRejoinKeepsTheServedValue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	dev := nvHeat.build(t, nvHeat.key)
	n := newNode(t, cfg)
	if err := n.Aggregator().Add(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ep, _ := endpointOf(t, n, nvHeat.key)
	path := attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	if st := dispatchWrite(t, n, path, int64(2100)); st != contract.StatusSuccess {
		t.Fatalf("write: %v", st)
	}
	nvRaise(t, n, ep)
	served := dispatchRead(t, n, path)
	if err := n.Aggregator().Remove(ctx, endpoint.StringKey(nvHeat.key)); err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, dev); err != nil {
		t.Fatal(err)
	}
	ep, ok := endpointOf(t, n, nvHeat.key)
	if !ok {
		t.Fatal("the device is not served after the Add")
	}
	if got := dispatchRead(t, n, attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)); got != served {
		t.Errorf("after the rejoin %s, served %s before it", got, served)
	}
}

// TestNonVolatileForgottenDeviceIsReleased: a Device the host forgets
// (Aggregator.Forget) has left for good; the persister lets go of its
// servers, so a change it makes afterwards is not stored for the key.
func TestNonVolatileForgottenDeviceIsReleased(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := memstore.New()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: mem, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	path := attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	if st := dispatchWrite(t, n, path, int64(2100)); st != contract.StatusSuccess {
		t.Fatalf("write: %v", st)
	}
	srv := n.Bridge().Topology().FindByID(ep).Source.(*device.Device).Server(thermostatdef.ClusterID)
	if err := n.Aggregator().Forget(ctx, endpoint.StringKey(nvHeat.key)); err != nil {
		t.Fatal(err)
	}
	if _, ok := endpointOf(t, n, nvHeat.key); ok {
		t.Fatal("the device is still served after Forget")
	}
	if err := srv.(specserver.AttributeSetter).SetAttributes(context.Background(), specbase.Values{thermostatdef.AttrOccupiedHeatingSetpoint: int16(2250)}); err != nil {
		t.Fatal(err)
	}
	key := "nonvolatile.thermo.0201.0012"
	if v, _, err := mem.GetSetting(ctx, store.Setting(key)); err != nil || v != "" {
		t.Errorf("stored %q (%v) after the forgotten device's change, want none", v, err)
	}
}

// nvLabelled is the kit Thermostat of nvHeat with UserLabel.
var nvLabelled = nvCase{key: "thermo", build: nvDevice(device.NewThermostat, thermostatdef.Declare{Features: thermostatdef.FeatureHeating}, userlabeldef.Declare{})}

// nvForgetCase writes the heating setpoint and the UserLabel list of
// nvLabelled's device on ep, and returns what the device served before.
func nvForgetCase(t *testing.T, n *node.Node, ep datatype.EndpointNumber) (heat, labels string) {
	t.Helper()
	heatPath := attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	labelPath := attrPath(ep, userlabeldef.ClusterID, userlabeldef.AttrLabelList)
	heat, labels = dispatchRead(t, n, heatPath), dispatchRead(t, n, labelPath)
	if s := dispatchWrite(t, n, heatPath, int64(2100)); s != contract.StatusSuccess {
		t.Fatalf("write heat: %v", s)
	}
	if s := dispatchWrite(t, n, labelPath, spec.List[userlabeldef.LabelStruct]{{Label: "room", Value: "attic"}}); s != contract.StatusSuccess {
		t.Fatalf("write labels: %v", s)
	}
	return heat, labels
}

// nvServedAsNew checks that the device Added under nvLabelled's key on n
// serves heat and labels, and that the store holds neither key.
func nvServedAsNew(t *testing.T, n *node.Node, st store.Settings, heat, labels string) {
	t.Helper()
	ep, ok := endpointOf(t, n, nvLabelled.key)
	if !ok {
		t.Fatal("the device is not served after the Add")
	}
	if got := dispatchRead(t, n, attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)); got != heat {
		t.Errorf("heating setpoint %s after Forget and Add, want the new device's %s", got, heat)
	}
	if got := dispatchRead(t, n, attrPath(ep, userlabeldef.ClusterID, userlabeldef.AttrLabelList)); got != labels {
		t.Errorf("LabelList %s after Forget and Add, want the new device's %s", got, labels)
	}
	for _, key := range []string{"nonvolatile.thermo.0201.0012", "bridged_user_label.thermo"} {
		if v, _, err := st.GetSetting(t.Context(), store.Setting(key)); err != nil || v != "" {
			t.Errorf("%s holds %q (%v) after Forget and Add", key, v, err)
		}
	}
}

// TestNonVolatileForgetErasesTheStoredValues: a key the host forgets
// (Aggregator.Forget) is Added afterwards as a new device would be: the
// forgotten device's stored nonvolatile values and its UserLabel list are
// erased, not restored to the device Added under the key.
func TestNonVolatileForgetErasesTheStoredValues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := memstore.New()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: mem, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvLabelled)
	heat, labels := nvForgetCase(t, n, ep)
	if err := n.Aggregator().Forget(ctx, endpoint.StringKey(nvLabelled.key)); err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, nvLabelled.build(t, nvLabelled.key)); err != nil {
		t.Fatal(err)
	}
	nvServedAsNew(t, n, mem, heat, labels)
}

// TestNonVolatileForgetBeforeStartErasesTheStoredValues: a key forgotten
// before the node starts — a device that left while the node was down,
// whose servers this run never met — is erased as well.
func TestNonVolatileForgetBeforeStartErasesTheStoredValues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := memstore.New()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: mem, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvLabelled)
	heat, labels := nvForgetCase(t, n, ep)
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	again := newNode(t, cfg)
	if err := again.Aggregator().Forget(ctx, endpoint.StringKey(nvLabelled.key)); err != nil {
		t.Fatal(err)
	}
	if err := again.Aggregator().Add(ctx, nvLabelled.build(t, nvLabelled.key)); err != nil {
		t.Fatal(err)
	}
	if err := again.Start(ctx); err != nil {
		t.Fatal(err)
	}
	nvServedAsNew(t, again, mem, heat, labels)
}

// TestNonVolatileForgetReportsAStoreError: a store that refuses the
// erasure fails Forget.
func TestNonVolatileForgetReportsAStoreError(t *testing.T) {
	t.Parallel()
	st := &refusingKeys{Port: memstore.New(), keys: []string{"nonvolatile."}}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	if s := dispatchWrite(t, n, attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint), int64(2100)); s != contract.StatusSuccess {
		t.Fatalf("write: %v", s)
	}
	st.refuse.Store(true)
	if err := n.Aggregator().Forget(t.Context(), endpoint.StringKey(nvHeat.key)); !errors.Is(err, errKeyRefused) {
		t.Errorf("Forget with the store refusing the erasure: %v, want %v", err, errKeyRefused)
	}
}

// TestNonVolatileChangeOwedWhileTheStoreRefuses: a change the store
// refuses is written when the node stops.
func TestNonVolatileChangeOwedWhileTheStoreRefuses(t *testing.T) {
	t.Parallel()
	st := &refusingKeys{Port: memstore.New(), keys: []string{"nonvolatile."}}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	path := attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	if s := dispatchWrite(t, n, path, int64(2100)); s != contract.StatusSuccess {
		t.Fatalf("write: %v", s)
	}
	st.refuse.Store(true)
	nvRaise(t, n, ep)
	st.refuse.Store(false)
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	key := "nonvolatile.thermo.0201.0012"
	if v, ok, err := st.GetSetting(t.Context(), store.Setting(key)); err != nil || !ok || v != nvStoredTLV(t, int64(2200)) {
		t.Errorf("stored %q (found %v, %v) after the stop, want 2200's TLV %q", v, ok, err, nvStoredTLV(t, int64(2200)))
	}
}

// TestAStopCutShortWritesTheOwedChange: a change the store refused is stored by the
// stop although the host's code does not return and no further Stop comes.
func TestAStopCutShortWritesTheOwedChange(t *testing.T) {
	t.Parallel()
	st := &refusingKeys{Port: memstore.New(), keys: []string{"nonvolatile."}}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	t.Cleanup(func() { close(release) })
	n.ObserveAsync(node.Observers{OnAttributeChanged: func(context.Context, node.AttributeChange) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	}})
	st.refuse.Store(true)
	nvRaise(t, n, ep)
	<-entered
	st.refuse.Store(false)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := n.Stop(ctx); !errors.Is(err, node.ErrStopIncomplete) {
		t.Errorf("Stop = %v, want ErrStopIncomplete", err)
	}
	if _, ok, err := st.GetSetting(t.Context(), store.Setting("nonvolatile.thermo.0201.0012")); err != nil || !ok {
		t.Errorf("the change is not stored when the stop gave up (%v)", err)
	}
}

// TestARefusedChangeIsStoredWhileTheNodeRuns: a change the store refused is stored
// once the store takes it, without another change and without a stop.
func TestARefusedChangeIsStoredWhileTheNodeRuns(t *testing.T) {
	t.Parallel()
	st := &refusingKeys{Port: memstore.New(), keys: []string{"nonvolatile."}}
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	cfg := minimalConfig(nil)
	cfg.Clock = clk
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	st.refuse.Store(true)
	nvRaise(t, n, ep)
	st.refuse.Store(false)
	if !advanceUntil(clk, 10*time.Minute, func() bool {
		_, ok, err := st.GetSetting(t.Context(), store.Setting("nonvolatile.thermo.0201.0012"))
		return err == nil && ok
	}) {
		t.Error("the refused change is still not stored")
	}
}

// TestNonVolatileHostRootServerIsTheHosts: a server the host mounts on the
// root (Config.RootServers) keeps its own state: a controller's write of
// its writable nonvolatile attribute is not stored, and the restart serves
// the host's Initial.
func TestNonVolatileHostRootServerIsTheHosts(t *testing.T) {
	t.Parallel()
	mem := memstore.New()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: mem, Endpoints: epmem.New()}
	hostFan := func(t *testing.T) contract.ClusterServer {
		t.Helper()
		srv, err := specserver.New(fancontroldef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{Initial: fancontroldef.Patch{
			FanMode: new(fancontroldef.FanModeEnum), FanModeSequence: new(fancontroldef.FanModeSequenceEnum),
			PercentCurrent: new(uint8), PercentSetting: new(spec.NullOf[uint8]()),
		}.AttributeValues()})
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	path := attrPath(0, fancontroldef.ClusterID, fancontroldef.AttrFanMode)
	c := cfg
	c.RootServers = []contract.ClusterServer{hostFan(t)}
	n, _ := nvRun(t, c, nvCase{})
	before := dispatchRead(t, n, path)
	if s := dispatchWrite(t, n, path, uint64(1)); s != contract.StatusSuccess {
		t.Fatalf("write: %v", s)
	}
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := mem.GetSetting(t.Context(), store.Setting("nonvolatile.@0.0202.0000")); err != nil || ok {
		t.Errorf("a key was stored for the host's root server: %q (found %v, %v)", v, ok, err)
	}
	c.RootServers = []contract.ClusterServer{hostFan(t)}
	again, _ := nvRun(t, c, nvCase{})
	if got := dispatchRead(t, again, path); got != before {
		t.Errorf("the host's FanMode after the restart %s, its Initial %s", got, before)
	}
}

// TestNonVolatileWriteNotHeldBehindAnotherAttributesVeto: a host's OnWrite
// veto that takes its time does not hold up a nonvolatile write of another
// endpoint.
func TestNonVolatileWriteNotHeldBehindAnotherAttributesVeto(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	slow := nvDevice(device.NewDimmableLight, levelcontroldef.Declare{OnWrite: func(context.Context, levelcontroldef.State, datatype.AttributeID) error {
		close(entered)
		<-release
		return nil
	}})
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	n := newNode(t, cfg)
	ctx := t.Context()
	for key, build := range map[string]func(*testing.T, string) node.Endpoint{"slow": slow, "quick": nvDevice(device.NewDimmableLight)} {
		if err := n.Aggregator().Add(ctx, build(t, key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	slowEP, _ := endpointOf(t, n, "slow")
	quickEP, _ := endpointOf(t, n, "quick")
	write := func(ep datatype.EndpointNumber, level uint64, out chan<- contract.Status) {
		res := endpoint.NewTopologyDispatcher(n.Bridge().Topology()).Write(ctx, contract.InternalSubject(), attrPath(ep, levelcontroldef.ClusterID, levelcontroldef.AttrStartUpCurrentLevel), im.AttributeValue{Value: level})
		status := contract.StatusFailure
		if len(res) == 1 {
			status = res[0].Status
		}
		out <- status
	}
	slowDone, quickDone := make(chan contract.Status, 1), make(chan contract.Status, 1)
	go write(slowEP, 10, slowDone)
	<-entered
	go write(quickEP, 20, quickDone)
	// The test's own deadline: the quick write takes no time of its own.
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case s := <-quickDone:
		if s != contract.StatusSuccess {
			t.Errorf("the other endpoint's write: %v", s)
		}
	case <-wait.Done():
		t.Error("the other endpoint's write waited for the slow veto")
		close(release)
		<-quickDone
		<-slowDone
		return
	}
	close(release)
	if s := <-slowDone; s != contract.StatusSuccess {
		t.Errorf("the vetoed write: %v", s)
	}
}

// TestNonVolatileWriteToAReplacedServerIsNotStored: a controller's write
// that reaches a Device's server after the host replaced the Device under
// the same key (a dispatcher of the topology before the replace) does not
// take the key from the new Device's server: the new server's later
// changes are stored, and the restart serves what it served.
func TestNonVolatileWriteToAReplacedServerIsNotStored(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	old := endpoint.NewTopologyDispatcher(n.Bridge().Topology())
	if err := n.Aggregator().Remove(ctx, endpoint.StringKey(nvHeat.key)); err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, nvHeat.build(t, nvHeat.key)); err != nil {
		t.Fatal(err)
	}
	// The write a controller sent before the replace, answered by the old
	// Device's server on the topology it was resolved on.
	old.Write(ctx, contract.SubjectOf(ctx), attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint), im.AttributeValue{Value: int64(2100)})
	ep, ok := endpointOf(t, n, nvHeat.key)
	if !ok {
		t.Fatal("the new Device is not served")
	}
	srv := n.Bridge().Topology().FindByID(ep).Source.(*device.Device).Server(thermostatdef.ClusterID)
	if err := srv.(specserver.AttributeSetter).SetAttributes(context.Background(), specbase.Values{thermostatdef.AttrOccupiedHeatingSetpoint: int16(2250)}); err != nil {
		t.Fatal(err)
	}
	path := func(ep datatype.EndpointNumber) im.ConcreteAttributePath {
		return attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	}
	served := dispatchRead(t, n, path(ep))
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	again, ep := nvRun(t, cfg, nvHeat)
	if got := dispatchRead(t, again, path(ep)); got != served {
		t.Errorf("after the restart %s, served %s before it", got, served)
	}
}

// recordingSettings records the settings written under its prefix.
type recordingSettings struct {
	store.Port
	prefix string
	mu     sync.Mutex
	writes []string
}

func (s *recordingSettings) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	if strings.HasPrefix(key.Name(), s.prefix) {
		s.mu.Lock()
		s.writes = append(s.writes, key.Name()+"="+value)
		s.mu.Unlock()
	}
	return s.Port.SetSetting(ctx, key, value)
}

// TestNonVolatileRestoreStoresNoValueNobodyChose: restoring a Thermostat
// whose stored cooling setpoint is below the Initial heating setpoint plus
// the deadband stores no heating setpoint but the one stored — a companion
// the restore moves on the way is not written over its own stored value.
func TestNonVolatileRestoreStoresNoValueNobodyChose(t *testing.T) {
	t.Parallel()
	st := &recordingSettings{Port: memstore.New(), prefix: "nonvolatile."}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	auto := nvCase{key: "thermo", build: nvDevice(device.NewThermostat, thermostatdef.Declare{Features: thermostatdef.FeatureHeating | thermostatdef.FeatureCooling | thermostatdef.FeatureAutoMode})}
	heat := func(ep datatype.EndpointNumber) im.ConcreteAttributePath {
		return attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	}
	cool := func(ep datatype.EndpointNumber) im.ConcreteAttributePath {
		return attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedCoolingSetpoint)
	}
	n, ep := nvRun(t, cfg, auto)
	if s := dispatchWrite(t, n, heat(ep), int64(1600)); s != contract.StatusSuccess {
		t.Fatalf("write heat: %v", s)
	}
	if s := dispatchWrite(t, n, cool(ep), int64(1900)); s != contract.StatusSuccess {
		t.Fatalf("write cool: %v", s)
	}
	served := []string{dispatchRead(t, n, heat(ep)), dispatchRead(t, n, cool(ep))}
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.writes = nil
	st.mu.Unlock()
	again, ep := nvRun(t, cfg, auto)
	if got := []string{dispatchRead(t, again, heat(ep)), dispatchRead(t, again, cool(ep))}; !slices.Equal(got, served) {
		t.Errorf("heat, cool after the restart %v, served %v before it", got, served)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.writes) != 0 {
		t.Errorf("the restore wrote %v", st.writes)
	}
}

// readCountingStore records the settings keys read while counting is
// armed.
type readCountingStore struct {
	store.Port
	counting atomic.Bool
	mu       sync.Mutex
	read     []string
}

func (s *readCountingStore) GetSetting(ctx context.Context, key store.SettingKey) (value string, found bool, err error) {
	if s.counting.Load() {
		s.mu.Lock()
		s.read = append(s.read, key.Name())
		s.mu.Unlock()
	}
	return s.Port.GetSetting(ctx, key)
}

// TestForgetErasesEveryKeyedRoot: a device forgotten (Aggregator.Forget) and Added again under its key
// starts from its declaration — the NodeLabel a controller wrote, the scene table, the Binding list, the
// ConfigurationVersion and the surface stored under the key are erased — and
// the erasure reads none of the keys it deletes: of the forgotten key's settings Forget reads only the
// endpoint-number reservation that names its parts. matter.js erases the persisted data of an endpoint
// it deletes (packages/node/src/endpoint/Endpoint.ts:958-966 at 2fc8945be).
func TestForgetErasesEveryKeyedRoot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := &readCountingStore{Port: memstore.New()}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	const bdbi, nodeLabel, configVersion = 0x0039, 0x0005, 0x0018
	declared := dispatchRead(t, n, attrPath(ep, bdbi, nodeLabel))
	if s := dispatchWrite(t, n, attrPath(ep, bdbi, nodeLabel), "written"); s != contract.StatusSuccess {
		t.Fatalf("NodeLabel write: %v", s)
	}
	keyed := map[store.SettingKey]string{
		store.Setting("bridged_node_label.thermo"):            "written",
		store.Setting("bridged_configuration_version.thermo"): "7",
		store.Setting("scenes.thermo"):                        `[{"FabricIndex":1,"GroupID":1,"SceneID":1}]`,
		store.Setting("binding.thermo"):                       `[{"node":5,"fabricIndex":1}]`,
		store.Setting("bridged_surface_digest.thermo"):        `{"digest":"00"}`,
	}
	if err := st.SetSettings(ctx, keyed); err != nil {
		t.Fatal(err)
	}
	st.counting.Store(true)
	if err := n.Aggregator().Forget(ctx, endpoint.StringKey(nvHeat.key)); err != nil {
		t.Fatal(err)
	}
	st.counting.Store(false)
	st.mu.Lock()
	for _, key := range st.read {
		if strings.Contains(key, nvHeat.key) && !strings.HasPrefix(key, "endpoint_number_reserved.") {
			t.Errorf("Forget read %q; want none of the keys it erases read", key)
		}
	}
	st.mu.Unlock()
	for key := range keyed {
		if v, ok, err := st.GetSetting(ctx, key); err != nil || ok {
			t.Errorf("%s = %q (found %v, %v) after Forget; want it erased", key, v, ok, err)
		}
	}
	if err := n.Aggregator().Add(ctx, nvHeat.build(t, nvHeat.key)); err != nil {
		t.Fatal(err)
	}
	again, ok := endpointOf(t, n, nvHeat.key)
	if !ok {
		t.Fatal("the device is not served after the Add")
	}
	if got := dispatchRead(t, n, attrPath(again, bdbi, nodeLabel)); got != declared {
		t.Errorf("NodeLabel after Forget and Add = %s; want the declaration's %s", got, declared)
	}
	if got := dispatchRead(t, n, attrPath(again, bdbi, configVersion)); got != "1" {
		t.Errorf("ConfigurationVersion after Forget and Add = %s; want 1, from scratch", got)
	}
}

// writeCountingStore counts the writes of one settings key.
type writeCountingStore struct {
	store.Port
	key    string
	writes atomic.Int32
}

func (s *writeCountingStore) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	if key.Name() == s.key {
		s.writes.Add(1)
	}
	return s.Port.SetSetting(ctx, key, value)
}

func (s *writeCountingStore) SetSettings(ctx context.Context, values map[store.SettingKey]string) error {
	if _, ok := values[store.Setting(s.key)]; ok {
		s.writes.Add(1)
	}
	return s.Port.SetSettings(ctx, values)
}

// TestNonVolatileWriteOfTheStoredValueStoresNothing: a controller's
// write of the value the store already holds for a nonvolatile attribute
// writes nothing again — the second of two equal writes leaves the
// store's write count at one.
func TestNonVolatileWriteOfTheStoredValueStoresNothing(t *testing.T) {
	t.Parallel()
	st := &writeCountingStore{Port: memstore.New(), key: "nonvolatile.thermo.0201.0012"}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	path := attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	for range 2 {
		if s := dispatchWrite(t, n, path, int64(2100)); s != contract.StatusSuccess {
			t.Fatalf("write: %v", s)
		}
	}
	if w := st.writes.Load(); w != 1 {
		t.Errorf("the store took %d writes of the key for two equal writes; want 1", w)
	}
	if v, ok, err := st.GetSetting(t.Context(), store.Setting(st.key)); err != nil || !ok || v != nvStoredTLV(t, int64(2100)) {
		t.Errorf("stored %q (found %v, %v); want 2100's TLV", v, ok, err)
	}
}

// TestNonVolatileWriteOfTheHeldValueStoresNothing: a controller's write
// of the value the server holds, under a key the store never held, stores
// nothing — matter.js notes and stores no unchanged field
// (Datasource.ts:1662-1668, :1692-1697 at 2fc8945be); a write that
// changes the value is stored.
func TestNonVolatileWriteOfTheHeldValueStoresNothing(t *testing.T) {
	t.Parallel()
	st := &writeCountingStore{Port: memstore.New(), key: "nonvolatile.thermo.0201.0012"}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	path := attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	held, err := strconv.ParseInt(dispatchRead(t, n, path), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if s := dispatchWrite(t, n, path, held); s != contract.StatusSuccess {
		t.Fatalf("write of the held %d: %v", held, s)
	}
	if w := st.writes.Load(); w != 0 {
		t.Errorf("the store took %d writes for a write of the held value; want none", w)
	}
	if _, ok, err := st.GetSetting(t.Context(), store.Setting(st.key)); err != nil || ok {
		t.Errorf("the key is stored (found %v, %v); want it absent", ok, err)
	}
	if s := dispatchWrite(t, n, path, held+100); s != contract.StatusSuccess {
		t.Fatalf("write of %d: %v", held+100, s)
	}
	if v, ok, err := st.GetSetting(t.Context(), store.Setting(st.key)); err != nil || !ok || v != nvStoredTLV(t, held+100) {
		t.Errorf("stored %q (found %v, %v); want %d's TLV", v, ok, err, held+100)
	}
}

// TestNonVolatileWriteOfTheHeldValueStoresAnOwedKey: the held-value skip
// of a controller's write does not apply to an owed key — a change the
// store refused under a key it never held. A write of the value the
// server holds then stores it.
func TestNonVolatileWriteOfTheHeldValueStoresAnOwedKey(t *testing.T) {
	t.Parallel()
	st := &refusingKeys{Port: memstore.New(), keys: []string{"nonvolatile."}}
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n, ep := nvRun(t, cfg, nvHeat)
	path := attrPath(ep, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint)
	const key = "nonvolatile.thermo.0201.0012"
	st.refuse.Store(true)
	nvRaise(t, n, ep)
	st.refuse.Store(false)
	if _, ok, err := st.GetSetting(t.Context(), store.Setting(key)); err != nil || ok {
		t.Fatalf("the refused change is stored (found %v, %v); the case needs it owed", ok, err)
	}
	held, err := strconv.ParseInt(dispatchRead(t, n, path), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if s := dispatchWrite(t, n, path, held); s != contract.StatusSuccess {
		t.Fatalf("write of the held %d: %v", held, s)
	}
	if v, ok, err := st.GetSetting(t.Context(), store.Setting(key)); err != nil || !ok || v != nvStoredTLV(t, held) {
		t.Errorf("stored %q (found %v, %v) after the write of the held %d, want its TLV", v, ok, err, held)
	}
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := st.GetSetting(t.Context(), store.Setting(key)); err != nil || !ok || v != nvStoredTLV(t, held) {
		t.Errorf("stored %q (found %v, %v) after the stop, want %d's TLV", v, ok, err, held)
	}
}
