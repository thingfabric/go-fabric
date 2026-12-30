// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/applicationbasic"
	launcherdef "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher"
	outputdef "thingfabric.dev/go-fabric/cluster/spec/audiooutput"
	channeldef "thingfabric.dev/go-fabric/cluster/spec/channel"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/contentcontrol"
	launchdef "thingfabric.dev/go-fabric/cluster/spec/contentlauncher"
	inputdef "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	mpdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	targetdef "thingfabric.dev/go-fabric/cluster/spec/targetnavigator"
	woldef "thingfabric.dev/go-fabric/cluster/spec/wakeonlan"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of two attributes of every
// media server is one commit, one change told.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	t.Run("*media.AppBasicServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter { t.Helper(); return newApp(t) }(t)
		paritytest.SetIsOneCommit(t, "*media.AppBasicServer", srv, map[datatype.AttributeID]any{
			basicdef.AttrVendorName: "Other", basicdef.AttrApplicationName: "Other App",
		})
	})
	t.Run("*media.AppLauncherServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter {
			t.Helper()
			return mustSetter(t)(media.NewAppLauncher(media.AppLauncherConfig{
				Version: versiontest.Profile(),
				Port:    &platform{app: newApp(t)}, Features: launcherdef.FeatureApplicationPlatform,
				Attributes: []datatype.AttributeID{launcherdef.AttrCurrentApp}, Initial: launcherdef.State{CatalogList: []uint16{123, 456}},
			}))
		}(t)
		paritytest.SetIsOneCommit(t, "*media.AppLauncherServer", srv, map[datatype.AttributeID]any{
			launcherdef.AttrCatalogList: []uint16{123},
			launcherdef.AttrCurrentApp:  launcherdef.ApplicationEPStruct{Application: launcherdef.ApplicationStruct{CatalogVendorId: 123, ApplicationId: "exampleid"}},
		})
	})
	t.Run("*media.ChannelsServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter {
			t.Helper()
			return mustSetter(t)(media.NewChannels(media.ChannelsConfig{Version: versiontest.Profile(), Port: &tuner{}, Features: 0xF, Attributes: []datatype.AttributeID{channeldef.AttrCurrentChannel}}))
		}(t)
		paritytest.SetIsOneCommit(t, "*media.ChannelsServer", srv, map[datatype.AttributeID]any{
			channeldef.AttrChannelList:    []channeldef.ChannelInfoStruct{{MajorNumber: 1}},
			channeldef.AttrCurrentChannel: channeldef.ChannelInfoStruct{MajorNumber: 1},
		})
	})
	t.Run("*media.ContentControlServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter {
			t.Helper()
			return mustSetter(t)(media.NewContentControl(media.ContentControlConfig{
				Version: versiontest.Profile(),
				Port:    &parental{pin: "123456"}, Features: allContentControl,
				Initial: ccdef.State{
					OnDemandRatings: []ccdef.RatingNameStruct{{RatingName: "G"}}, ScheduledContentRatings: []ccdef.RatingNameStruct{{RatingName: "TV-Y"}},
					BlockChannelList: []ccdef.BlockChannelStruct{}, BlockApplicationList: []ccdef.AppInfoStruct{}, BlockContentTimeWindow: []ccdef.TimeWindowStruct{},
				},
			}))
		}(t)
		paritytest.SetIsOneCommit(t, "*media.ContentControlServer", srv, map[datatype.AttributeID]any{ccdef.AttrEnabled: true, ccdef.AttrBlockUnrated: true})
	})
	t.Run("*media.ContentLauncherServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter {
			t.Helper()
			return mustSetter(t)(media.NewContentLauncher(media.ContentLauncherConfig{Version: versiontest.Profile(), Port: &launcher{}, Features: 0x1F}))
		}(t)
		paritytest.SetIsOneCommit(t, "*media.ContentLauncherServer", srv, map[datatype.AttributeID]any{
			launchdef.AttrAcceptHeader: []string{"text/html"}, launchdef.AttrSupportedStreamingProtocols: launchdef.SupportedProtocolsDash,
		})
	})
	t.Run("*media.InputsServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter {
			t.Helper()
			return mustSetter(t)(media.NewInputs(media.InputsConfig{Version: versiontest.Profile(), Port: &inputs{}, Features: 1, Initial: inputdef.State{InputList: []inputdef.InputInfoStruct{}}}))
		}(t)
		paritytest.SetIsOneCommit(t, "*media.InputsServer", srv, map[datatype.AttributeID]any{
			inputdef.AttrInputList:    []inputdef.InputInfoStruct{{Index: 1, InputType: inputdef.InputTypeHdmi, Name: "HDMI"}},
			inputdef.AttrCurrentInput: uint8(1),
		})
	})
	t.Run("*media.OutputsServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter {
			t.Helper()
			return mustSetter(t)(media.NewOutputs(media.OutputsConfig{Version: versiontest.Profile(), Port: &outputs{}, Features: 1, Initial: outputdef.State{OutputList: hdmiOutputs()}}))
		}(t)
		paritytest.SetIsOneCommit(t, "*media.OutputsServer", srv, map[datatype.AttributeID]any{
			outputdef.AttrOutputList:    []outputdef.OutputInfoStruct{{Index: 1, OutputType: outputdef.OutputTypeHdmi, Name: "TV"}},
			outputdef.AttrCurrentOutput: uint8(1),
		})
	})
	t.Run("*media.PlaybackServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter { t.Helper(); p, _ := newPlayer(t); return p }(t)
		paritytest.SetIsOneCommit(t, "*media.PlaybackServer", srv, map[datatype.AttributeID]any{
			mpdef.AttrCurrentState: mpdef.PlaybackStatePlaying, mpdef.AttrPlaybackSpeed: float32(1),
		})
	})
	t.Run("*media.TargetsServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter { t.Helper(); return newTargets(t) }(t)
		paritytest.SetIsOneCommit(t, "*media.TargetsServer", srv, map[datatype.AttributeID]any{
			targetdef.AttrTargetList:    []targetdef.TargetInfoStruct{{Identifier: 1, Name: "home"}},
			targetdef.AttrCurrentTarget: uint8(1),
		})
	})
	t.Run("*media.WakeOnLanServer", func(t *testing.T) {
		t.Parallel()
		srv := func(t *testing.T) paritytest.OneCommitSetter {
			t.Helper()
			return mustSetter(t)(media.NewWakeOnLan(media.WakeOnLanConfig{
				Version:    versiontest.Profile(),
				Attributes: []datatype.AttributeID{woldef.AttrMacAddress, woldef.AttrLinkLocalAddress},
				Initial:    woldef.State{MacAddress: "02005E102001", LinkLocalAddress: []byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}},
			}))
		}(t)
		paritytest.SetIsOneCommit(t, "*media.WakeOnLanServer", srv, map[datatype.AttributeID]any{
			woldef.AttrMacAddress: "02005E102002", woldef.AttrLinkLocalAddress: []byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2},
		})
	})
}

// mustSetter fails t on a constructor's error and returns its server.
func mustSetter(t *testing.T) func(paritytest.OneCommitSetter, error) paritytest.OneCommitSetter {
	t.Helper()
	return func(srv paritytest.OneCommitSetter, err error) paritytest.OneCommitSetter {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
}
