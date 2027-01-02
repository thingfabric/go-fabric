// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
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
