// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"
	"time"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/opstate"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/tlv"
)

// colourServer is a bridged ColorControl server that reports as
// cluster/light's does: every change to its change listeners at once, the
// quieter ("Q") attributes to its report listeners by their throttle.
type colourServer struct {
	cluster.AttributeChanges
}

func (*colourServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return uint8(0), true
}

func (*colourServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*colourServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (c *colourServer) MatterDescribe() contract.ClusterDescription {
	d := contract.ClusterDescription{}
	d.ID = ccdef.ClusterID
	d.Reportable = nil
	return d
}

// TestQuieterServerAttributeAdvancesAtTheChange: on a bridged endpoint the
// DataVersion of a cluster whose server throttles a quieter attribute's
// report advances when the attribute changes — one advance for a change of
// a quieter and a plain attribute together —, and the throttle's report
// advances nothing more; RemainingTime, which matter.js serves from an
// accessor, advances at its report, which is its change. matter.js
// advances the version at the commit that changed a value, a quieter one's
// included (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673
// at 2fc8945be), and at a quiet emit only for a dynamic property
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:261-262,
// Datasource.ts:845-854 at 2fc8945be) — of the two clusters here, ColorControl's
// remainingTime
// (packages/node/src/behaviors/color-control/ColorControlServer.ts:2128-2145).
// A change a controller's write made keeps the dispatcher's advance, and
// a change while a command runs against the cluster advances at the
// command's end, whether or not its report went out inside the command,
// and its report after the command advances nothing.
func TestQuieterServerAttributeAdvancesAtTheChange(t *testing.T) {
	t.Parallel()

	t.Run("OperationalState CountdownTime", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			clk := clocktest.New(time.Unix(5000, 0))
			srv, err := opstate.NewOperationalState(opstate.Config{
				Version:    versiontest.Profile(),
				States:     []opstate.StateEntry{{ID: opstate.StateStopped}, {ID: opstate.StateError}},
				Attributes: []datatype.AttributeID{opdef.AttrCountdownTime}, Clock: clk,
			})
			if err != nil {
				t.Fatal(err)
			}
			h := newAppHarness(t, appDevice{deviceType: 0x0073, servers: []contract.ClusterServer{srv}})
			h.bridge.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
			ep := h.bridge.Topology().FindByID(datatype.EndpointNumber(h.endpoints[0x0073]))
			v0 := ep.ClusterDataVersion(srv.MatterDescribe().ID)
			step := func(when string, advance uint32) {
				t.Helper()
				if got := ep.ClusterDataVersion(srv.MatterDescribe().ID); got != v0+datatype.DataVersion(advance) {
					t.Fatalf("%s: DataVersion %d, want %d", when, got, v0+datatype.DataVersion(advance))
				}
			}
			u := func(v uint32) *uint32 { return &v }
			if err := srv.SetCountdownTime(context.Background(), u(600)); err != nil {
				t.Fatal(err)
			}
			step("from null, reported at once", 1)
			if err := srv.SetCountdownTime(context.Background(), u(599)); err != nil {
				t.Fatal(err)
			}
			step("a change the throttle holds", 2)
			clk.Advance(time.Second)
			step("the throttle's deferred report", 2)
		})
	})

	t.Run("ColorControl", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			srv := &colourServer{}
			h := newAppHarness(t, appDevice{deviceType: 0x0073, servers: []contract.ClusterServer{srv}})
			mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
			h.bridge.AttachSubscriptionManager(mgr)
			ep := h.bridge.Topology().FindByID(datatype.EndpointNumber(h.endpoints[0x0073]))
			v0 := ep.ClusterDataVersion(ccdef.ClusterID)
			step := func(when string, advance uint32) {
				t.Helper()
				if got := ep.ClusterDataVersion(ccdef.ClusterID); got != v0+datatype.DataVersion(advance) {
					t.Fatalf("%s: DataVersion %d, want %d", when, got, v0+datatype.DataVersion(advance))
				}
			}
			host := contract.OriginHostSet
			srv.ChangedUnstated(context.Background(), host, ccdef.AttrCurrentHue, ccdef.AttrColorMode)
			srv.ReportFrom(context.Background(), host, ccdef.AttrColorMode)
			step("a quieter and a plain attribute in one change", 1)
			srv.ChangedUnstated(context.Background(), host, ccdef.AttrCurrentHue)
			step("a change the throttle holds", 2)
			srv.ReportFrom(context.Background(), host, ccdef.AttrCurrentHue)
			step("the throttle's report", 2)
			srv.NotifyUnstated(context.Background(), contract.OriginCommand, ccdef.AttrRemainingTime)
			step("RemainingTime", 3)
			srv.NotifyUnstated(context.Background(), contract.OriginControllerWrite, ccdef.AttrColorMode)
			step("a controller's write", 3)

			key := invokedCluster{ep.ID, ccdef.ClusterID}
			h.bridge.wiring.commitTable().begin(key)
			srv.ChangedUnstated(context.Background(), contract.OriginCommand, ccdef.AttrCurrentHue)
			step("a change while a command runs", 3)
			end := h.bridge.wiring.commitTable().end(key)
			if len(end.changed) != 0 || !end.advance {
				t.Fatalf("the command's commit holds %+v; want nothing reported and the advance owed", end)
			}
			h.bridge.reportCommandChange(t.Context(), h.bridge.Topology(), mgr, key, end)
			step("the command's end", 4)
			srv.ReportFrom(context.Background(), contract.OriginCommand, ccdef.AttrCurrentHue)
			step("its report after the command", 4)
		})
	})
}

// engineLevelPort is a dimmer whose level moves when the server hands it a
// MoveToLevel, as the kit's transition engine drives a host.
type engineLevelPort struct {
	notifyingLevelPort
	level uint8
}

func (p *engineLevelPort) CurrentLevel(context.Context) (uint8, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.level, true
}

func (p *engineLevelPort) MoveToLevel(_ context.Context, req lvldef.MoveToLevelRequest) error {
	p.mu.Lock()
	p.level = req.Level
	p.mu.Unlock()
	return nil
}

// TestQuieterChangeDuringACommandAdvancesAtTheCommand: CurrentLevel of the
// kit's engine LevelControl without LT, changed by two MoveToLevel within
// one quiet interval, advances the cluster's DataVersion at each command —
// the second change too, whose report the throttle holds back — and a
// re-wiring before the throttle's report loses no advance. matter.js
// advances the version at the commit that changed a value
// (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673 at
// 2fc8945be), a quieter property's included, whenever its report goes out.
func TestQuieterChangeDuringACommandAdvancesAtTheCommand(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		clk := clocktest.New(time.Unix(5000, 0))
		port := &engineLevelPort{level: 10}
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: port, Transitions: &levelcontrol.Transitions{Clock: clk}}))
		h := newAppHarness(t, appDevice{deviceType: 0x0101, servers: []contract.ClusterServer{srv}})
		h.bridge.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		epID := h.endpoints[0x0101]
		ep := h.bridge.Topology().FindByID(datatype.EndpointNumber(epID))
		v0 := ep.ClusterDataVersion(lvldef.ClusterID)
		step := func(when string, advance uint32) {
			t.Helper()
			if got := ep.ClusterDataVersion(lvldef.ClusterID); got != v0+datatype.DataVersion(advance) {
				t.Fatalf("%s: DataVersion %d, want %d", when, got, v0+datatype.DataVersion(advance))
			}
		}
		moveTo := func(level uint64) {
			t.Helper()
			reply := h.invoke(datatype.EndpointNumber(epID), lvldef.ClusterID, lvldef.CmdMoveToLevel, func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), level)
				enc.PutUint(tlv.ContextTag(1), 0)
				enc.PutUint(tlv.ContextTag(2), 0)
				enc.PutUint(tlv.ContextTag(3), 0)
			})
			if _, _, status, _ := invokeResult(t, reply); status != 0 {
				t.Fatalf("MoveToLevel %d: status 0x%02X", level, status)
			}
			if l, _ := port.CurrentLevel(context.Background()); uint64(l) != level {
				t.Fatalf("MoveToLevel %d: the port is at %d", level, l)
			}
		}
		moveTo(50)
		step("the first MoveToLevel", 1)
		moveTo(100)
		step("a second MoveToLevel within the quiet interval", 2)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := h.bridge.Reassemble(ctx); err != nil {
			t.Fatal(err)
		}
		clk.Advance(cluster.QuietMinimumInterval)
		step("the throttle's report after a re-wiring", 2)
	})
}
