// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	obs "thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/surface"
)

// TestNonVolatileSettingKeys holds the settings key of each kind of value to
// what earlier releases wrote: a database of theirs reads back.
func TestNonVolatileSettingKeys(t *testing.T) {
	t.Parallel()
	keyed := nvSlotOf(&endpoint.Endpoint{Version: versiontest.Profile(), ID: 7, SourceKey: endpoint.StringKey("lamp.ab")}, onoffdef.ClusterID)
	numbered := nvSlotOf(&endpoint.Endpoint{Version: versiontest.Profile(), ID: 7}, onoffdef.ClusterID)
	for want, id := range map[string]nvID{
		"nonvolatile.lamp.ab.0006.4003":    {slot: keyed, attribute: onoffdef.AttrStartUpOnOff},
		"nonvolatile.@7.0006.4003":         {slot: numbered, attribute: onoffdef.AttrStartUpOnOff},
		"nonvolatile.lamp.ab.0006.timed":   {slot: keyed, kept: contract.KeptTimed},
		"nonvolatile.lamp.ab.0006.lockout": {slot: keyed, kept: contract.KeptLockout},
		"nonvolatile.lamp.ab.0006.session": {slot: keyed, kept: contract.KeptSession},
		"nonvolatile.x.fff1fc00.fff10001":  {slot: nvSlot{"x", 0xFFF1FC00}, attribute: datatype.AttributeID(0xFFF10001)},
		"bridged_user_label.x":             bridgedLabelID("x"),
	} {
		if got := id.setting(); got != want {
			t.Errorf("%+v is kept under %q, want %q", id, got, want)
		}
	}
}

// TestAForgottenDeviceLeavesNoKeyState: a bridge whose devices come under ever new
// keys keeps nothing of the ones it forgot.
func TestAForgottenDeviceLeavesNoKeyState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	n := newMDNSTestNode(t, mdnsTestConfig(t))
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	held := func() int {
		n.nonVolatile.mu.Lock()
		defer n.nonVolatile.mu.Unlock()
		return len(n.nonVolatile.keys)
	}
	cycle := func(name string) {
		key := endpoint.StringKey(name)
		light, err := device.NewOnOffLight(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: key, Name: name}, onoffdef.Declare{Initial: onoffdef.Patch{OnOff: new(true)}})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Aggregator().Add(ctx, light); err != nil {
			t.Fatal(err)
		}
		if err := n.Aggregator().Forget(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	cycle("light 0")
	after := held()
	for i := range 20 {
		cycle(fmt.Sprintf("light %d", i+1))
	}
	if got := held(); got > after {
		t.Errorf("%d key states after 21 forgotten devices, %d after the first", got, after)
	}
}

// gatedStore is a store port that refuses every erasure of settings while refuse holds.
type gatedStore struct {
	*memstore.Store
	refuse atomic.Bool
}

var errErasureRefused = errors.New("the store takes no erasure")

func (s *gatedStore) DeleteSettings(ctx context.Context, keys ...store.SettingKey) error {
	if s.refuse.Load() {
		return errErasureRefused
	}
	return s.Store.DeleteSettings(ctx, keys...)
}

// keyStateBridge is a started node whose persister the tests below count.
type keyStateBridge struct {
	*testing.T
	n  *Node
	st *gatedStore
}

func newKeyStateBridge(t *testing.T) *keyStateBridge {
	t.Helper()
	st := &gatedStore{Store: memstore.New()}
	cfg := mdnsTestConfig(t)
	cfg.Store = StorePorts{Credentials: st, Endpoints: epmem.New()}
	n := newMDNSTestNode(t, cfg)
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	b := &keyStateBridge{T: t, n: n, st: st}
	// The first device brings what stays for good; the count starts after it.
	b.add("first")
	return b
}

func (b *keyStateBridge) held() int {
	b.n.nonVolatile.mu.Lock()
	defer b.n.nonVolatile.mu.Unlock()
	return len(b.n.nonVolatile.keys)
}

func (b *keyStateBridge) add(name string) {
	b.Helper()
	light, err := device.NewOnOffLight(b.Context(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(name), Name: name}, onoffdef.Declare{Initial: onoffdef.Patch{OnOff: new(true)}})
	if err != nil {
		b.Fatal(err)
	}
	if err := b.n.Aggregator().Add(b.Context(), light); err != nil {
		b.Fatal(err)
	}
}

func (b *keyStateBridge) forget(name string, want error) {
	b.Helper()
	if err := b.n.Aggregator().Forget(b.Context(), endpoint.StringKey(name)); !errors.Is(err, want) {
		b.Fatalf("Forget %s: %v, want %v", name, err, want)
	}
}

// assemble is an assembly that adds and takes nothing.
func (b *keyStateBridge) assemble() {
	b.Helper()
	if err := b.n.Aggregator().reassemble(b.Context()); err != nil {
		b.Fatal(err)
	}
}

// startUp is the served OnOff server of the device and the path of its StartUpOnOff.
func (b *keyStateBridge) startUp(name string) (*endpoint.Endpoint, contract.ClusterServer) {
	b.Helper()
	ep := b.n.assembled(endpoint.StringKey(name))
	for _, srv := range endpoint.ClusterServers(ep) {
		if srv.MatterDescribe().ID == onoffdef.ClusterID {
			return ep, srv
		}
	}
	b.Fatalf("%s serves no OnOff", name)
	return nil, nil
}

// TestARefusedErasureLeavesNoKeyState: the states of a device go with it although the
// store refused to erase its values, whether or not the erasure lands later.
func TestARefusedErasureLeavesNoKeyState(t *testing.T) {
	t.Parallel()
	for _, later := range []bool{false, true} {
		t.Run(fmt.Sprintf("lands later %v", later), func(t *testing.T) {
			t.Parallel()
			b := newKeyStateBridge(t)
			before := b.held()
			for i := range 5 {
				name := fmt.Sprintf("light %d", i)
				b.add(name)
				b.st.refuse.Store(true)
				b.forget(name, errErasureRefused)
				b.st.refuse.Store(false)
				if later {
					b.forget(name, nil)
				}
			}
			b.assemble()
			if got := b.held(); got != before {
				t.Errorf("%d key states after the forgotten devices, %d before", got, before)
			}
		})
	}
}

// TestAWriteUnderWayKeepsItsKeyStateUntilItEnds: a device forgotten while a write of it
// runs leaves nothing once the write ended, however many assemblies ran meanwhile, and a
// write that comes after it is let go leaves nothing either.
func TestAWriteUnderWayKeepsItsKeyStateUntilItEnds(t *testing.T) {
	t.Parallel()
	b := newKeyStateBridge(t)
	before := b.held()
	b.add("light")
	ep, srv := b.startUp("light")
	write := func() func(bool) {
		done, err := b.n.nonVolatile.PersistWrite(b.Context(), ep, srv, onoffdef.AttrStartUpOnOff, im.AttributeValue{Value: uint64(1)})
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	done := write()
	if done == nil {
		t.Fatal("the persister does not keep the write")
	}
	b.forget("light", nil)
	b.assemble()
	if b.held() == before {
		t.Fatal("the state of a write under way is gone")
	}
	done(true)
	b.assemble()
	if got := b.held(); got != before {
		t.Errorf("%d key states after the write ended, %d before the device", got, before)
	}
	if late := write(); late != nil {
		t.Error("a write to a server let go is kept")
	}
	b.assemble()
	if got := b.held(); got != before {
		t.Errorf("%d key states after a late write, %d before the device", got, before)
	}
}

// TestKeptStateNeedsAStableKey: under a number alone a state would be the next
// device's.
func TestKeptStateNeedsAStableKey(t *testing.T) {
	t.Parallel()
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Bridged: true})
	if err != nil {
		t.Fatal(err)
	}
	for name, ep := range map[string]*endpoint.Endpoint{
		"keyed":    {Version: versiontest.Profile(), ID: 7, SourceKey: endpoint.StringKey("lamp")},
		"numbered": {Version: versiontest.Profile(), ID: 7},
	} {
		if got := keptStates(ep, srv); (len(got) != 0) != (name == "keyed") {
			t.Errorf("%s: kept %t", name, len(got) != 0)
		}
	}
}

// kindsOf is a server with one state of each kind.
type kindsOf struct {
	contract.ClusterServer
	kinds []contract.KeptStateKind
}

type bareState struct {
	contract.KeptState
	kind contract.KeptStateKind
}

func (s bareState) Kind() contract.KeptStateKind { return s.kind }

func (k *kindsOf) MatterKeptStates() (states []contract.KeptState) {
	for _, kind := range k.kinds {
		states = append(states, bareState{kind: kind})
	}
	return states
}

// TestAnUnknownKindIsNamed: a state of a kind the node does not store is left out, and
// the log says so.
func TestAnUnknownKindIsNamed(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	v := &nonVolatile{n: &Node{logger: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))}}
	srv := &kindsOf{kinds: []contract.KeptStateKind{contract.KeptSession, "mood"}}
	ep := &endpoint.Endpoint{Version: versiontest.Profile(), ID: 7, SourceKey: endpoint.StringKey("lamp")}
	if got := keptStates(ep, srv); len(got) != 1 || got[0].Kind() != contract.KeptSession {
		t.Errorf("stores %v", got)
	}
	v.logUnknownKinds(t.Context(), nvSlotOf(ep, 6), srv)
	if got := log.String(); !strings.Contains(got, "kind=mood") || strings.Contains(got, "kind=session") {
		t.Errorf("logged %q", got)
	}
}

// panickingSettingStore is a store port whose writes of a nonvolatile attribute panic
// while broken is set.
type panickingSettingStore struct {
	*memstore.Store
	broken atomic.Bool
}

func (s *panickingSettingStore) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	if s.broken.Load() && strings.HasPrefix(key.Name(), "nonvolatile.") {
		panic("the store is broken")
	}
	return s.Store.SetSetting(ctx, key, value)
}

// TestAWriteTheStorePanickedOverBlocksNoLaterOne: the write of a kept attribute fails
// with the store's panic, and the next write of it goes through.
func TestAWriteTheStorePanickedOverBlocksNoLaterOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := &panickingSettingStore{Store: memstore.New()}
	cfg := mdnsTestConfig(t)
	cfg.Store = StorePorts{Credentials: st, Endpoints: epmem.New()}
	n := newMDNSTestNode(t, cfg)
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	key := endpoint.StringKey("light")
	light, err := device.NewOnOffLight(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: key, Name: "light"}, onoffdef.Declare{})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, light); err != nil {
		t.Fatal(err)
	}
	number, _ := light.EndpointNumber()
	top := n.Bridge().Topology()
	ep := top.FindByID(number)
	var srv contract.ClusterServer
	for _, s := range endpoint.ClusterServers(ep) {
		if s.MatterDescribe().ID == onoffdef.ClusterID {
			srv = s
		}
	}
	write := func(v onoffdef.StartUpOnOffEnum) error {
		done, err := top.Persister.PersistWrite(ctx, ep, srv, onoffdef.AttrStartUpOnOff, im.AttributeValue{Value: uint64(v)})
		if done != nil {
			done(false)
		}
		return err
	}
	st.broken.Store(true)
	if err := write(onoffdef.StartUpOnOffOn); !obs.Panicked(err) {
		t.Fatalf("the write answered %v, want the store's panic", err)
	}
	st.broken.Store(false)
	done := make(chan error, 1)
	go func() { done <- write(onoffdef.StartUpOnOffToggle) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the next write: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the next write waits for the one whose store panicked")
	}
}
