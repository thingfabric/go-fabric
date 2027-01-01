// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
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
		"nonvolatile.lamp.ab.0006.timed":   {slot: keyed, timed: true},
		"nonvolatile.lamp.ab.0006.lockout": {slot: keyed, timed: true, lockout: true},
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

// TestTimedKeyNeedsAStableKey: under a number alone a duration would be the next
// device's.
func TestTimedKeyNeedsAStableKey(t *testing.T) {
	t.Parallel()
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Bridged: true})
	if err != nil {
		t.Fatal(err)
	}
	v := &nonVolatile{}
	for name, ep := range map[string]*endpoint.Endpoint{
		"keyed":    {Version: versiontest.Profile(), ID: 7, SourceKey: endpoint.StringKey("lamp")},
		"numbered": {Version: versiontest.Profile(), ID: 7},
	} {
		if got := v.timedKeys(ep, nvSlotOf(ep, onoffdef.ClusterID), srv); (len(got) != 0) != (name == "keyed") {
			t.Errorf("%s: kept %t", name, len(got) != 0)
		}
	}
}
