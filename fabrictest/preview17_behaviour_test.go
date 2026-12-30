// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package fabrictest_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/media"
	"thingfabric.dev/go-fabric/cluster/modeselect"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	playbackdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/surface"
)

// acrossVersions are a node and a controller of different Matter versions.
var acrossVersions = []struct{ node, controller surface.Version }{
	{versiontest.Current, surface.Matter17}, {surface.Matter17, versiontest.Current},
}

// eachPair runs fn for the two pairs of [acrossVersions].
func eachPair(t *testing.T, fn func(t *testing.T, nodeAt, controllerAt surface.Version)) {
	t.Helper()
	for _, v := range acrossVersions {
		t.Run("node "+string(v.node)+", controller "+string(v.controller), func(t *testing.T) {
			t.Parallel()
			fn(t, v.node, v.controller)
		})
	}
}

// hostOf is a host's endpoint of a device type with its own servers.
type hostOf struct {
	key     string
	typ     datatype.DeviceTypeID
	servers []contract.ClusterServer
}

func (h hostOf) MatterDeviceType() datatype.DeviceTypeID { return h.typ }

func (h hostOf) MatterClusterServers() []contract.ClusterServer { return h.servers }

func (h hostOf) Spec() endpoint.Spec {
	return endpoint.Spec{StableKey: endpoint.StringKey(h.key), DeviceType: h.typ, FriendlyName: h.key, Source: h}
}

// pairOf commissions a device with the endpoint h across the versions and
// returns the endpoint's number.
func pairOf(t *testing.T, site *fabrictest.Site, h hostOf, controllerAt surface.Version) (*fabrictest.Pair, datatype.EndpointNumber) {
	t.Helper()
	p := site.CommissionedPair(fabrictest.PairOptions{
		Device:     fabrictest.Topology{Bridged: []node.Endpoint{h}},
		Controller: fabrictest.ControllerOptions{Version: controllerAt},
	})
	ep, ok := p.Device.EndpointOf(h.key)
	if !ok {
		t.Fatalf("no endpoint %q", h.key)
	}
	return p, ep
}

// lampModes is a lamp with the modes 1 and 2.
type lampModes struct {
	mu   sync.Mutex
	mode uint8
}

func (*lampModes) ModeDescription(context.Context) string      { return "Effect" }
func (*lampModes) ModeNamespace(context.Context) (uint8, bool) { return 0, false }
func (*lampModes) SupportedModes(context.Context) []msdef.ModeOptionStruct {
	return []msdef.ModeOptionStruct{{Label: "calm", Mode: 1}, {Label: "lively", Mode: 2}}
}

func (m *lampModes) CurrentMode(context.Context) uint8 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mode
}

func (m *lampModes) ChangeToMode(_ context.Context, mode uint8) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = mode
	return nil
}

// TestScenesAcrossVersions: the node's version decides what a scene holds. A
// node of 1.7 brings back CurrentHue and ModeSelect's mode, also for a
// controller of 1.6; a node of 1.6 leaves both where they are, also for a
// controller of 1.7.
func TestScenesAcrossVersions(t *testing.T) {
	t.Parallel()
	eachPair(t, func(t *testing.T, nodeAt, controllerAt surface.Version) {
		t.Helper()
		ctx, profile := testContext(t), profileOf(t, nodeAt)
		on, err := onoff.New(onoff.Config{Version: profile, Features: onoffdef.FeatureLighting})
		if err != nil {
			t.Fatal(err)
		}
		hs := ccdef.EnhancedColorModeCurrentHueAndCurrentSaturation
		color, err := light.New(light.Config{
			Version: profile, Features: ccdef.FeatureHueSaturation | ccdef.FeatureXy | ccdef.FeatureColorTemperature,
			MinMireds: 153, MaxMireds: 500, InitialMireds: 250, OnOff: on,
			InitialColorMode: &hs, InitialHue: 100, InitialSaturation: 200,
		})
		if err != nil {
			t.Fatal(err)
		}
		modes, err := modeselect.New(modeselect.Config{Version: profile, Source: &lampModes{mode: 1}})
		if err != nil {
			t.Fatal(err)
		}
		site := fabrictest.NewSite(t, fabrictest.Options{Version: nodeAt})
		p, ep := pairOf(t, site, hostOf{"lamp", device.ExtendedColorLightID, []contract.ClusterServer{on, color, modes}}, controllerAt)

		invoke := func(req spec.RequestPayload) client.Result {
			t.Helper()
			r, err := fabrictest.Invoke(ctx, p, ep, req)
			if err != nil {
				t.Fatalf("%T: %v", req, err)
			}
			return r
		}
		number := func(cluster datatype.ClusterID, id datatype.AttributeID) uint64 {
			t.Helper()
			r, err := fabrictest.Read(ctx, p, client.AttributeAt(ep, cluster, id))
			if err != nil {
				t.Fatal(err)
			}
			return r.Value.El.Uint
		}
		invoke(onoffdef.OnRequest{})
		invoke(scenesdef.StoreSceneRequest{SceneId: 1})
		invoke(ccdef.MoveToHueAndSaturationRequest{Hue: 20, Saturation: 30})
		invoke(msdef.ChangeToModeRequest{NewMode: 2})
		if hue, mode := number(ccdef.ClusterID, ccdef.AttrCurrentHue), number(msdef.ClusterID, msdef.AttrCurrentMode); hue != 20 || mode != 2 {
			t.Fatalf("hue %d, mode %d after the commands", hue, mode)
		}
		invoke(scenesdef.RecallSceneRequest{SceneId: 1, TransitionTime: new(spec.ValueOf(uint32(0)))})
		wantHue, wantMode := uint64(20), uint64(2)
		if nodeAt == surface.Matter17 {
			wantHue, wantMode = 100, 1
		}
		if hue, sat := number(ccdef.ClusterID, ccdef.AttrCurrentHue), number(ccdef.ClusterID, ccdef.AttrCurrentSaturation); hue != wantHue || sat != 200 {
			t.Errorf("recalled hue %d, saturation %d; want %d, 200", hue, sat, wantHue)
		}
		if mode := number(msdef.ClusterID, msdef.AttrCurrentMode); mode != wantMode {
			t.Errorf("recalled mode %d, want %d", mode, wantMode)
		}
	})
}

// groupedCover records where a cover is told to move.
type groupedCover struct {
	mu    sync.Mutex
	moved []closuredef.TargetPositionEnum
}

func (c *groupedCover) MoveTo(_ context.Context, to closuredef.TargetPositionEnum) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.moved = append(c.moved, to)
	return nil
}

func (*groupedCover) Stop(context.Context) error { return nil }

func (c *groupedCover) moves() []closuredef.TargetPositionEnum {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.moved)
}

// TestGroupedMoveToAcrossVersions: a closure of a node of 1.7 moves by
// GroupedMoveTo, to it alone and as a member of a group, whatever the
// controller's version; a node of 1.6 answers UNSUPPORTED_COMMAND and moves
// for neither, and still for MoveTo.
func TestGroupedMoveToAcrossVersions(t *testing.T) {
	t.Parallel()
	eachPair(t, func(t *testing.T, nodeAt, controllerAt surface.Version) {
		t.Helper()
		const group = 0x0101
		ctx, cover := testContext(t), &groupedCover{}
		srv, err := closure.NewControl(closure.ControlConfig{Version: profileOf(t, nodeAt), Mover: cover})
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.SetMainState(ctx, closuredef.MainStateStopped); err != nil {
			t.Fatal(err)
		}
		lamp, err := onoff.New(onoff.Config{Version: profileOf(t, nodeAt), Features: onoffdef.FeatureLighting})
		if err != nil {
			t.Fatal(err)
		}
		site := fabrictest.NewSite(t, fabrictest.Options{Version: nodeAt})
		dev := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{hostOf{"cover", device.OnOffPlugInUnitID, []contract.ClusterServer{lamp, srv}}}})
		c, n := controllerWith(ctx, t, site, dev, controllerAt)
		ep, ok := dev.EndpointOf("cover")
		if !ok {
			t.Fatal("no endpoint")
		}
		invoke := func(at datatype.EndpointNumber, req spec.RequestPayload) error {
			return site.Run(ctx, func(ctx context.Context) error {
				_, err := n.Invoke(ctx, at, req, client.InvokeOptions{})
				return err
			})
		}
		open, closed := closuredef.TargetPositionMoveToFullyOpen, closuredef.TargetPositionMoveToFullyClosed
		grouped := func(to closuredef.TargetPositionEnum) closuredef.GroupedMoveToRequest {
			return closuredef.GroupedMoveToRequest{Position: &to}
		}
		var want []closuredef.TargetPositionEnum
		if nodeAt == surface.Matter17 {
			want = append(want, open)
		}
		if err := invoke(ep, grouped(open)); nodeAt == surface.Matter17 && err != nil {
			t.Errorf("GroupedMoveTo: %v", err)
		} else if se, refused := errors.AsType[*client.StatusError](err); nodeAt != surface.Matter17 && (!refused || se.Status != contract.StatusUnsupportedCommand) {
			t.Errorf("GroupedMoveTo: %v, want UNSUPPORTED_COMMAND", err)
		}
		if got := cover.moves(); !slices.Equal(got, want) {
			t.Fatalf("moved %v, want %v", got, want)
		}

		keys := controller.GroupKeySet{GroupKeySetID: 5, EpochKey0: bytes.Repeat([]byte{1}, 16), EpochStart0: 1}
		if err := invoke(0, groupcastdef.JoinGroupRequest{
			GroupId: group, Endpoints: []datatype.EndpointNumber{ep}, KeySetId: keys.GroupKeySetID, Key: new(keys.EpochKey0),
			UseAuxiliaryAcl: new(true), McastAddrPolicy: new(groupcastdef.MulticastAddrPolicyIanaAddr),
		}); err != nil {
			t.Fatalf("JoinGroup: %v", err)
		}
		if err := site.Eventually(ctx, "the cover on the shared address", func() bool { return site.Net().Members(groups.IANAGroupcastAddress) == 1 }); err != nil {
			t.Fatal(err)
		}
		if err := c.Groups().Set(ctx, controller.Group{ID: group, KeySet: keys, AddressPolicy: controller.GroupAddressIANA}); err != nil {
			t.Fatal(err)
		}
		if err := c.Groups().Invoke(ctx, group, grouped(closed), controller.GroupRequestOptions{}); err != nil {
			t.Fatal(err)
		}
		// On behind it shows that the group's messages arrive, so one that
		// moves nothing was refused, not lost. It waits for the first to be
		// done: a node takes a message overtaken by a later one as a repeat.
		if err := site.Settle(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.Groups().Invoke(ctx, group, onoffdef.OnRequest{}, controller.GroupRequestOptions{}); err != nil {
			t.Fatal(err)
		}
		if nodeAt == surface.Matter17 {
			want = append(want, closed)
		}
		if err := site.Eventually(ctx, "the group's messages", func() bool { return lamp.OnOff() && len(cover.moves()) >= len(want) }); err != nil {
			t.Fatal(err)
		}
		if got := cover.moves(); !slices.Equal(got, want) {
			t.Errorf("moved %v after the group message, want %v", got, want)
		}
		if err := invoke(ep, closuredef.MoveToRequest{Position: &open}); err != nil {
			t.Fatal(err)
		}
		if got := cover.moves(); !slices.Equal(got, append(want, open)) {
			t.Errorf("moved %v after MoveTo", got)
		}
	})
}

// controllerWith opens a controller of the version on the site and pairs dev.
func controllerWith(ctx context.Context, t *testing.T, site *fabrictest.Site, dev *fabrictest.Device, version surface.Version) (*controller.Controller, *client.Node) {
	t.Helper()
	code, err := setup.ManualCode(dev.Discriminator(), dev.Passcode())
	if err != nil {
		t.Fatal(err)
	}
	var (
		c *controller.Controller
		n *client.Node
	)
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{Version: version})
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		c, err = controller.New(ctx, cfg)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = site.Run(ctx, c.Close)
	})
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		n, err = c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	}); err != nil {
		t.Fatalf("Pair: %v", err)
	}
	return c, n
}

// TestOnTimeReportsAcrossVersions counts what a subscriber gets of OnTime and
// OffWaitTime in the sequence of connectedhomeip
// src/python_testing/TC_OO_2_8.py at 043d5633: three reports each from a node
// of 1.7, every step of the countdown from one of 1.6, whatever the
// subscriber's version.
func TestOnTimeReportsAcrossVersions(t *testing.T) {
	t.Parallel()
	eachPair(t, func(t *testing.T, nodeAt, controllerAt surface.Version) {
		t.Helper()
		ctx := testContext(t)
		site := fabrictest.NewSite(t, fabrictest.Options{Version: nodeAt})
		lamp, err := onoff.New(onoff.Config{Version: profileOf(t, nodeAt), Features: onoffdef.FeatureLighting, TimeSource: site.Clock()})
		if err != nil {
			t.Fatal(err)
		}
		p, ep := pairOf(t, site, hostOf{"lamp", device.OnOffPlugInUnitID, []contract.ClusterServer{lamp}}, controllerAt)

		var (
			mu     sync.Mutex
			values = map[datatype.AttributeID][]uint64{}
		)
		req := client.SubscribeRequest{Updated: func(_ context.Context, r *client.Report) error {
			mu.Lock()
			defer mu.Unlock()
			for _, a := range r.Attributes {
				values[a.Path.Attribute] = append(values[a.Path.Attribute], a.Value.El.Uint)
			}
			return nil
		}}
		for _, id := range []datatype.AttributeID{onoffdef.AttrOnTime, onoffdef.AttrOffWaitTime} {
			req.Attributes = append(req.Attributes, client.AttributeAt(ep, onoffdef.ClusterID, id))
		}
		req.MinIntervalFloor, req.MaxIntervalCeiling = client.Interval(0), client.Interval(time.Minute)
		sub, err := fabrictest.Subscribe(ctx, p, req)
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Close()
		mu.Lock()
		clear(values) // the priming report
		mu.Unlock()

		timedOff := func(onTime, offWait uint16, wait time.Duration) {
			t.Helper()
			if _, err := fabrictest.Invoke(ctx, p, ep, onoffdef.OnWithTimedOffRequest{OnTime: onTime, OffWaitTime: offWait}); err != nil {
				t.Fatal(err)
			}
			for range wait / (500 * time.Millisecond) {
				if err := site.Step(ctx, 500*time.Millisecond); err != nil {
					t.Fatal(err)
				}
			}
		}
		timedOff(5, 5, 0)
		timedOff(100, 20, 5*time.Second)
		timedOff(150, 100, 20*time.Second)
		mu.Lock()
		defer mu.Unlock()
		if nodeAt != surface.Matter17 {
			if got := values[onoffdef.AttrOnTime]; len(got) < 20 {
				t.Errorf("OnTime reported as %v, want the countdown", got)
			}
			return
		}
		for id, want := range map[datatype.AttributeID][]uint64{onoffdef.AttrOnTime: {100, 150, 0}, onoffdef.AttrOffWaitTime: {20, 100, 0}} {
			// A report is read when it leaves, and the countdown goes on until
			// then: a value may be some tenths of a second lower.
			if got := values[id]; !slices.EqualFunc(got, want, func(g, w uint64) bool { return g <= w && w-g < 10 }) {
				t.Errorf("attribute 0x%04X reported as %v, want %v", id, got, want)
			}
		}
	})
}

// player is a player whose transport does nothing.
type player struct{}

func (player) Play(context.Context, *playbackdef.State) (playbackdef.PlaybackResponse, error) {
	return playbackdef.PlaybackResponse{}, nil
}

func (player) Pause(context.Context, *playbackdef.State) (playbackdef.PlaybackResponse, error) {
	return playbackdef.PlaybackResponse{}, nil
}

func (player) Stop(context.Context, *playbackdef.State) (playbackdef.PlaybackResponse, error) {
	return playbackdef.PlaybackResponse{}, nil
}

// TestPlaybackContentAcrossVersions: the controller's typed state has what a
// node of 1.7 states of AvailableCommands and ContentInfo, also at 1.6, and
// neither from a node of 1.6.
func TestPlaybackContentAcrossVersions(t *testing.T) {
	t.Parallel()
	eachPair(t, func(t *testing.T, nodeAt, controllerAt surface.Version) {
		t.Helper()
		ctx := testContext(t)
		srv, err := media.NewPlayback(media.PlaybackConfig{Version: profileOf(t, nodeAt), Port: player{}, Initial: playbackdef.State{
			AvailableCommands: &[]uint32{uint32(playbackdef.CmdPlay), uint32(playbackdef.CmdPause)},
			ContentInfo:       &playbackdef.ContentInfoStruct{ContentType: playbackdef.MediaTypeMusic},
		}})
		if err != nil {
			t.Fatal(err)
		}
		lamp, err := onoff.New(onoff.Config{Version: profileOf(t, nodeAt), Features: onoffdef.FeatureLighting})
		if err != nil {
			t.Fatal(err)
		}
		site := fabrictest.NewSite(t, fabrictest.Options{Version: nodeAt})
		p, ep := pairOf(t, site, hostOf{"player", device.OnOffPlugInUnitID, []contract.ClusterServer{lamp, srv}}, controllerAt)
		values, err := fabrictest.ReadCluster(ctx, p, ep, playbackdef.ClusterID)
		if err != nil {
			t.Fatal(err)
		}
		st, _ := playbackdef.StateFrom(values)
		if nodeAt != surface.Matter17 {
			if st.AvailableCommands != nil || st.ContentInfo != nil {
				t.Errorf("a node of 1.6 states %v, %v", st.AvailableCommands, st.ContentInfo)
			}
			return
		}
		if st.AvailableCommands == nil || !slices.Equal(*st.AvailableCommands, []uint32{uint32(playbackdef.CmdPlay), uint32(playbackdef.CmdPause)}) {
			t.Errorf("AvailableCommands %v", st.AvailableCommands)
		}
		if st.ContentInfo == nil || st.ContentInfo.ContentType != playbackdef.MediaTypeMusic {
			t.Errorf("ContentInfo %+v", st.ContentInfo)
		}
	})
}
