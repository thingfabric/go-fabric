// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package media_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
	"thingfabric.dev/go-fabric/cluster/spec"
	logindef "thingfabric.dev/go-fabric/cluster/spec/accountlogin"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/applicationbasic"
	launcherdef "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher"
	outputdef "thingfabric.dev/go-fabric/cluster/spec/audiooutput"
	channeldef "thingfabric.dev/go-fabric/cluster/spec/channel"
	observerdef "thingfabric.dev/go-fabric/cluster/spec/contentappobserver"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/contentcontrol"
	launchdef "thingfabric.dev/go-fabric/cluster/spec/contentlauncher"
	keypaddef "thingfabric.dev/go-fabric/cluster/spec/keypadinput"
	lowpowerdef "thingfabric.dev/go-fabric/cluster/spec/lowpower"
	inputdef "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	mpdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	targetdef "thingfabric.dev/go-fabric/cluster/spec/targetnavigator"
	woldef "thingfabric.dev/go-fabric/cluster/spec/wakeonlan"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestParityMatterJS_MediaServers: each of the fourteen servers serves its
// generated definition, held against the matter.js snapshot
// (spectest.CheckDefinition), with the cluster id and revision of its
// element file at 2fc8945be (packages/model/src/standard/elements/
// <name>.element.ts: the Cluster(...) id and the ClusterRevision default),
// and a full feature selection checked against the conformance
// (spectest.CheckServer: mandatory elements present, disallowed ones
// absent, GeneratedCommandList, privileges, read-only writes refused).
func TestParityMatterJS_MediaServers(t *testing.T) {
	t.Parallel()
	must := func(srv contract.ClusterServer, err error) contract.ClusterServer {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	player, _ := newPlayer(t)
	app := newApp(t)
	for _, c := range []struct {
		element  string
		id       uint32
		revision uint16
		def      *spec.Cluster
		srv      contract.ClusterServer
		features uint32
	}{
		// media-playback.element.ts:19-21
		{"media-playback", 0x0506, 2, mpdef.Definition(versiontest.Profile()), player, uint32(allPlaybackFeatures)},
		// keypad-input.element.ts:18-20
		{"keypad-input", 0x0509, 1, keypaddef.Definition(versiontest.Profile()), must(media.NewKeypad(media.KeypadConfig{Version: versiontest.Profile(), Port: &keypad{}, Features: 7})), 7},
		// content-launcher.element.ts:18-20
		{"content-launcher", 0x050A, 2, launchdef.Definition(versiontest.Profile()), must(media.NewContentLauncher(media.ContentLauncherConfig{Version: versiontest.Profile(), Port: &launcher{}, Features: 0x1F})), 0x1F},
		// application-launcher.element.ts:18-20
		{"application-launcher", 0x050C, 2, launcherdef.Definition(versiontest.Profile()), must(media.NewAppLauncher(media.AppLauncherConfig{
			Version: versiontest.Profile(),
			Port:    &platform{app: app}, Features: 1, Attributes: []datatype.AttributeID{launcherdef.AttrCurrentApp},
			Initial: launcherdef.State{CatalogList: []uint16{}},
		})), 1},
		// application-basic.element.ts:17-19
		{"application-basic", 0x050D, 1, basicdef.Definition(versiontest.Profile()), app, 0},
		// account-login.element.ts:18-20
		{"account-login", 0x050E, 2, logindef.Definition(versiontest.Profile()), must(media.NewAccountLogin(media.AccountLoginConfig{Version: versiontest.Profile(), Port: &login{}})), 0},
		// audio-output.element.ts:18-20
		{"audio-output", 0x050B, 1, outputdef.Definition(versiontest.Profile()), must(media.NewOutputs(media.OutputsConfig{
			Version: versiontest.Profile(),
			Port:    &outputs{}, Features: 1, Initial: outputdef.State{OutputList: hdmiOutputs()},
		})), 1},
		// channel.element.ts:18-20
		{"channel", 0x0504, 2, channeldef.Definition(versiontest.Profile()), must(media.NewChannels(media.ChannelsConfig{
			Version: versiontest.Profile(),
			Port:    &tuner{}, Features: 0xF, Attributes: []datatype.AttributeID{channeldef.AttrCurrentChannel},
		})), 0xF},
		// target-navigator.element.ts:19-21
		{"target-navigator", 0x0505, 2, targetdef.Definition(versiontest.Profile()), must(media.NewTargets(media.TargetsConfig{
			Version: versiontest.Profile(),
			Port:    targets{}, Initial: targetdef.State{TargetList: []targetdef.TargetInfoStruct{}},
		})), 0},
		// media-input.element.ts:18-20
		{"media-input", 0x0507, 1, inputdef.Definition(versiontest.Profile()), must(media.NewInputs(media.InputsConfig{
			Version: versiontest.Profile(),
			Port:    &inputs{}, Features: 1, Initial: inputdef.State{InputList: []inputdef.InputInfoStruct{}},
		})), 1},
		// low-power.element.ts:16-20
		{"low-power", 0x0508, 1, lowpowerdef.Definition(versiontest.Profile()), must(media.NewLowPower(media.LowPowerConfig{Version: versiontest.Profile(), Port: &sleeper{}})), 0},
		// wake-on-lan.element.ts:12-14
		{"wake-on-lan", 0x0503, 1, woldef.Definition(versiontest.Profile()), must(media.NewWakeOnLan(media.WakeOnLanConfig{Version: versiontest.Profile()})), 0},
		// content-control.element.ts:19-21
		{"content-control", 0x050F, 1, ccdef.Definition(versiontest.Profile()), must(media.NewContentControl(media.ContentControlConfig{
			Version: versiontest.Profile(),
			Port:    &parental{}, Features: allContentControl,
			Initial: ccdef.State{
				OnDemandRatings: []ccdef.RatingNameStruct{}, ScheduledContentRatings: []ccdef.RatingNameStruct{},
				BlockChannelList: []ccdef.BlockChannelStruct{}, BlockApplicationList: []ccdef.AppInfoStruct{},
				BlockContentTimeWindow: []ccdef.TimeWindowStruct{},
			},
		})), uint32(allContentControl)},
		// content-app-observer.element.ts:18-20
		{"content-app-observer", 0x0510, 1, observerdef.Definition(versiontest.Profile()), must(media.NewContentAppObserver(media.ContentAppObserverConfig{Version: versiontest.Profile(), Port: observer{}})), 0},
	} {
		t.Run(c.element, func(t *testing.T) {
			t.Parallel()
			spectest.CheckDefinition(t, versiontest.Profile(), c.def)
			if c.def.ID != datatype.ClusterID(c.id) || c.def.Revision != c.revision {
				t.Errorf("definition 0x%04X revision %d, want 0x%04X revision %d", c.def.ID, c.def.Revision, c.id, c.revision)
			}
			if c.srv.MatterDescribe().ID != datatype.ClusterID(c.id) {
				t.Errorf("server cluster 0x%04X", c.srv.MatterDescribe().ID)
			}
			if v, ok := c.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); !ok || v != c.revision {
				t.Errorf("ClusterRevision %v", v)
			}
			spectest.CheckServer(t, c.srv, c.def, c.features)
		})
	}
}
