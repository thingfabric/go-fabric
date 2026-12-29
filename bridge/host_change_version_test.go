// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/lock"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// movingLevelPort is a LevelControl port whose CurrentLevel the device
// moves by itself (move), notifying its change.
type movingLevelPort struct {
	*notifyingLevelPort
	level atomic.Uint32
}

func (p *movingLevelPort) CurrentLevel(context.Context) (uint8, bool) {
	return uint8(p.level.Load()), true
} //nolint:gosec // set below to a uint8

func (p *movingLevelPort) move(level uint8) func() {
	return func() {
		p.level.Store(uint32(level))
		p.fire()
	}
}

// TestHostChangeAdvancesOnceOnAHandOffServer: a host's change of a value
// outside any write or command — a hand-off server over a port that is a
// [contract.ChangeNotifier] — advances its cluster's DataVersion once and
// is reported once. matter.js advances the version once per commit that
// changed a value (packages/node/src/behavior/state/managed/
// Datasource.ts:1672-1673 at 2fc8945be); a notification that moved nothing
// advances nothing.
func TestHostChangeAdvancesOnceOnAHandOffServer(t *testing.T) {
	t.Parallel()
	t.Run("LevelControl CurrentLevel", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			port := &movingLevelPort{notifyingLevelPort: &notifyingLevelPort{}}
			port.level.Store(100)
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: port}))
			h := newAppHarness(t, appDevice{deviceType: 0x0101, servers: []contract.ClusterServer{srv}})
			epID := h.endpoints[0x0101]
			w := watchCluster(t, h, datatype.EndpointNumber(epID), lvldef.ClusterID)
			w.expect("a host change outside a write", port.move(40), lvldef.AttrCurrentLevel, 1, 1)
			// The second change within the quieter's interval is reported by
			// its throttle later; its advance is at once.
			if advanced, _ := w.step(port.move(41), lvldef.AttrCurrentLevel); advanced != 1 {
				t.Errorf("a second host change: DataVersion advanced %d, want 1", advanced)
			}
			w.expect("a notification that moved nothing", port.fire, lvldef.AttrCurrentLevel, 0, 0)
		})
	})

	// The port is the server's Source and its notifier is
	// the endpoint source's too, so one host notification reaches the
	// server's forward and the bridge's own subscription; the notifier's
	// callbacks run in map order, both orders over repeated runs.
	t.Run("LevelControl CurrentLevel, the port's notifier also the endpoint source's", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			port := &movingLevelPort{notifyingLevelPort: &notifyingLevelPort{}}
			port.level.Store(100)
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: port}))
			d := notifyingAppDevice{appDevice: appDevice{deviceType: 0x0101, servers: []contract.ClusterServer{srv}}, hostNotifier: &port.hostNotifier}
			h := newNotifyingAppHarness(t, d)
			epID := h.endpoints[0x0101]
			w := watchCluster(t, h, datatype.EndpointNumber(epID), lvldef.ClusterID)
			w.expect("a host change outside a write", port.move(40), lvldef.AttrCurrentLevel, 1, 1)
			w.expect("a notification that moved nothing", port.fire, lvldef.AttrCurrentLevel, 0, 0)
		})
	})

	t.Run("DoorLock LockState, a pull server over a notifying source", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			src := &movingLock{hostNotifier: &hostNotifier{}}
			srv := mustServer(lock.New(context.Background(), lock.Config{Version: versiontest.Profile(), Source: src}))
			h := newAppHarness(t, appDevice{deviceType: 0x000A, servers: []contract.ClusterServer{srv}})
			epID := h.endpoints[0x000A]
			w := watchCluster(t, h, datatype.EndpointNumber(epID), lockdef.ClusterID)
			w.expect("a host change outside a write", src.set(false), lockdef.AttrLockState, 1, 1)
			w.expect("a notification that moved nothing", src.fire, lockdef.AttrLockState, 0, 0)
		})
	})

	t.Run("ColorControl, the host's Set beside the endpoint source's notifier", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			srv := mustServer(light.New(light.Config{Version: versiontest.Profile(), InitialMireds: 250}))
			d := notifyingAppDevice{appDevice: appDevice{deviceType: 0x010C, servers: []contract.ClusterServer{srv}}, hostNotifier: &hostNotifier{}}
			h := newNotifyingAppHarness(t, d)
			epID := h.endpoints[0x010C]
			w := watchCluster(t, h, datatype.EndpointNumber(epID), ccdef.ClusterID)
			set := func() {
				srv.Set(context.Background(), ccdef.Color{Mode: light.ColorModeColorTemperature, ColorTemperatureMireds: 300})
				d.fire()
			}
			w.expect("the host's Set, then its notifier", set, ccdef.AttrColorTemperatureMireds, 1, 1)
			w.expect("a notification that moved nothing", d.fire, ccdef.AttrColorTemperatureMireds, 0, 0)
		})
	})

	t.Run("a generated server's Set beside the endpoint source's notifier", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			srv, err := specserver.New(hepa.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(hepa.FeatureCondition)},
				specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrCondition: uint8(40), hepa.AttrChangeIndication: hepa.ChangeIndicationOk}})
			if err != nil {
				t.Fatal(err)
			}
			d := notifyingAppDevice{appDevice: appDevice{deviceType: 0x002D, servers: []contract.ClusterServer{srv}}, hostNotifier: &hostNotifier{}}
			h := newNotifyingAppHarness(t, d)
			epID := h.endpoints[0x002D]
			w := watchCluster(t, h, datatype.EndpointNumber(epID), hepa.ClusterID)
			set := func(v uint8) func() { return func() { _ = srv.Set(context.Background(), hepa.AttrCondition, v) } }
			w.expect("the host's Set, then its notifier", func() { set(30)(); d.fire() }, hepa.AttrCondition, 1, 1)
			w.expect("the host's Set alone", set(20), hepa.AttrCondition, 1, 1)
			w.expect("its notifier later", d.fire, hepa.AttrCondition, 0, 0)
		})
	})
}

// movingLock is a lock source whose bolt the device moves by itself.
type movingLock struct {
	*hostNotifier
	unlocked atomic.Bool
}

func (*movingLock) IsJammed(context.Context) bool { return false }
func (l *movingLock) IsLocked(context.Context) (locked, observed bool) {
	return !l.unlocked.Load(), true
}
func (*movingLock) LockDoor(context.Context) error   { return nil }
func (*movingLock) UnlockDoor(context.Context) error { return nil }
func (*movingLock) UnboltDoor(context.Context) error { return nil }

func (l *movingLock) set(locked bool) func() {
	return func() {
		l.unlocked.Store(!locked)
		l.fire()
	}
}
