// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/color-control/ColorControlServerTest.ts
// at 2fc8945be: the case of describe "ColorControl stop" in which
// StopMoveStep leaves a running colour loop and its remaining time alone.
// The cyclic hue transition is ported in cluster/transition
// (TestCyclicHueDownwards), other stop cases in this package
// (TestStopMoveStepReportsZero, TestRemainingTimeOnStops,
// TestColorControlStop, TestColorControlStopU5).
//
// matter.js runs the case on a MockServerNode; the port runs it on a
// fabrictest extended colour light (an OnOff server and the ColorControl
// server with every feature, colorLightState's state,
// ColorControlServerTest.ts:1174-1193), the commands local calls inside
// Device.Act, MockTime.advance the site's fake clock. "accepts a primary a
// light supplies without stating the number of primaries" is
// TestParityMatterJS_ColorControlPrimaries. The cases in which the
// application states the end time, "clears the end time the application
// states on StopMoveStep" among them, have no port: the Go server keeps no
// application-stated transitionEndTime
// (notes/parity/by_design.md BD-Matter-LevelControl-NativeRamp).
package light_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/onoff"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// colorLoopActive is ColorLoopActive Active (color-control.element.ts:160).
const colorLoopActive uint8 = 1

// deviceTypeExtendedColorLight is ExtendedColorLight (0x010D).
const deviceTypeExtendedColorLight uint16 = 0x010D

// colorNode is setup() (ColorControlServerTest.ts:1121-1162): a started
// fabrictest device serving the light, and the RemainingTime reports.
type colorNode struct {
	site *fabrictest.Site
	dev  *fabrictest.Device
	srv  *light.ColorControlServer

	mu      sync.Mutex
	reports []uint16
}

func setupColorNode(t *testing.T) *colorNode {
	t.Helper()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	onOff, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Initial: onoffdef.Patch{OnOff: new(true)}, Bridged: true, TimeSource: site.Clock()})
	if err != nil {
		t.Fatal(err)
	}
	hs := light.ColorModeHueSaturation
	srv, err := light.New(light.Config{
		Version: versiontest.Profile(),
		Features: ccdef.FeatureHueSaturation | ccdef.FeatureEnhancedHue | ccdef.FeatureColorLoop |
			ccdef.FeatureXy | ccdef.FeatureColorTemperature,
		MinMireds: 153, MaxMireds: 370, CoupleColorTempToLevelMinMireds: 153,
		InitialColorMode: &hs, ManageTransitions: true, OnOff: onOff, Clock: site.Clock(),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := &colorNode{site: site, srv: srv}
	srv.OnAttributeReport(func(_ context.Context, change contract.Change) { // the wire's view
		ids := change.Attributes
		if !slices.Contains(ids, ccdef.AttrRemainingTime) {
			return
		}
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrRemainingTime)
		rt, _ := v.(uint16)
		c.mu.Lock()
		c.reports = append(c.reports, rt)
		c.mu.Unlock()
	})
	c.dev = site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{fabrictest.Endpoint("light:1", datatype.DeviceTypeID(deviceTypeExtendedColorLight), onOff, srv)}})
	return c
}

// invoke is setup()'s invoke: one local command.
func (c *colorNode) invoke(t *testing.T, cmd datatype.CommandID, fields any) {
	t.Helper()
	if err := c.dev.Act(func(*node.Node) error {
		_, err := c.srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, fields)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (c *colorNode) wantReports(t *testing.T, want ...uint16) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.reports, want) {
		t.Errorf("RemainingTime reports %v, want %v", c.reports, want)
	}
}

func (c *colorNode) read(t *testing.T, attr datatype.AttributeID) any {
	t.Helper()
	v, ok := c.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
	if !ok {
		t.Fatalf("attribute 0x%04X not served", attr)
	}
	return v
}

func TestParityMatterJS_ColorControlServerTest(t *testing.T) {
	t.Run("ColorControl stop", func(t *testing.T) {
		t.Run("stops the saturation, reports zero and keeps a color loop running on StopMoveStep", func(t *testing.T) {
			c := setupColorNode(t)
			c.invoke(t, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{
				UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: ccdef.ColorLoopActionActivateFromEnhancedCurrentHue,
				Direction: ccdef.ColorLoopDirectionIncrement, Time: 25, StartHue: 0,
			})
			c.invoke(t, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 254, TransitionTime: 100})
			c.wantReports(t, 100)
			c.invoke(t, ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{})
			c.wantReports(t, 100, 0) // the loop has no end, so nothing steps to an end (2fc8945be)
			if got := c.read(t, ccdef.AttrColorLoopActive); got != colorLoopActive {
				t.Errorf("ColorLoopActive %v, want Active", got)
			}
			before := c.read(t, ccdef.AttrEnhancedCurrentHue)
			c.site.Fake().Advance(time.Second)
			c.site.Fake().Yield()
			if after := c.read(t, ccdef.AttrEnhancedCurrentHue); after == before {
				t.Errorf("EnhancedCurrentHue still %v a second later: the loop stopped", after)
			}
		})
	})
}
