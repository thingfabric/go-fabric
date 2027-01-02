// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// countedOnOff is a host's On/Off port that counts its listeners.
type countedOnOff struct {
	notifyingOnOff
	listeners int
}

func (o *countedOnOff) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	o.listeners++
	stop := o.notifyingOnOff.OnAttributeChange(cb)
	return func() {
		o.listeners--
		stop()
	}
}

// TestAClosedServerLetsGoOfTheHostsOnOff: a host that keeps its On/Off port and builds
// the device anew leaves no listener of the old one on it, and a server mounted again
// follows the port again.
func TestAClosedServerLetsGoOfTheHostsOnOff(t *testing.T) {
	t.Parallel()
	o := &countedOnOff{notifyingOnOff: notifyingOnOff{on: true}}
	var srv *levelcontrol.Server
	for range 10 {
		srv = mustServer(levelcontrol.New(levelcontrol.PortConfig{
			Version: versiontest.Profile(), Source: newDevice(10, true), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
			Transitions: &levelcontrol.Transitions{OnOff: o},
		}))
		if err := srv.MatterStart(t.Context()); err != nil {
			t.Fatal(err)
		}
		if o.listeners != 1 {
			t.Fatalf("%d listeners while one server is mounted, want 1", o.listeners)
		}
		if err := srv.MatterClose(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if o.listeners != 0 {
		t.Errorf("%d listeners once every server is closed, want none", o.listeners)
	}
	if err := srv.MatterStart(t.Context()); err != nil || o.listeners != 1 {
		t.Errorf("a server mounted again: %v, %d listeners, want 1", err, o.listeners)
	}
}
