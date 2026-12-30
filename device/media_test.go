// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
	"thingfabric.dev/go-fabric/cluster/onoff"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/applicationbasic"
	launcherdef "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher"
	outputdef "thingfabric.dev/go-fabric/cluster/spec/audiooutput"
	launchdef "thingfabric.dev/go-fabric/cluster/spec/contentlauncher"
	keypaddef "thingfabric.dev/go-fabric/cluster/spec/keypadinput"
	inputdef "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	mpdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// mediaPort is one host port for every media server the three device
// types mount: each command succeeds and changes nothing.
type mediaPort struct{}

func (mediaPort) Play(context.Context, *mpdef.State) (mpdef.PlaybackResponse, error) {
	return mpdef.PlaybackResponse{}, nil
}

func (mediaPort) Pause(context.Context, *mpdef.State) (mpdef.PlaybackResponse, error) {
	return mpdef.PlaybackResponse{}, nil
}

func (mediaPort) Stop(context.Context, *mpdef.State) (mpdef.PlaybackResponse, error) {
	return mpdef.PlaybackResponse{}, nil
}

func (mediaPort) SendKey(context.Context, keypaddef.SendKeyRequest) (keypaddef.SendKeyResponse, error) {
	return keypaddef.SendKeyResponse{}, nil
}

func (mediaPort) LaunchContent(context.Context, *launchdef.State, launchdef.LaunchContentRequest) (launchdef.LauncherResponse, error) {
	return launchdef.LauncherResponse{}, nil
}

func (mediaPort) LaunchURL(context.Context, *launchdef.State, launchdef.LaunchUrlRequest) (launchdef.LauncherResponse, error) {
	return launchdef.LauncherResponse{}, nil
}

func (mediaPort) LaunchApp(context.Context, *launcherdef.State, launcherdef.LaunchAppRequest) (launcherdef.LauncherResponse, error) {
	return launcherdef.LauncherResponse{}, nil
}

func (mediaPort) StopApp(context.Context, *launcherdef.State, launcherdef.StopAppRequest) (launcherdef.LauncherResponse, error) {
	return launcherdef.LauncherResponse{}, nil
}

func (mediaPort) HideApp(context.Context, *launcherdef.State, launcherdef.HideAppRequest) (launcherdef.LauncherResponse, error) {
	return launcherdef.LauncherResponse{}, nil
}

func (mediaPort) SelectInput(context.Context, *inputdef.State, inputdef.SelectInputRequest) error {
	return nil
}

func (mediaPort) ShowInputStatus(context.Context, *inputdef.State) error { return nil }

func (mediaPort) HideInputStatus(context.Context, *inputdef.State) error { return nil }

func (mediaPort) SelectOutput(context.Context, *outputdef.State, outputdef.SelectOutputRequest) error {
	return nil
}

// built is v, or a panic for a construction the test's own fixture got
// wrong.
func built[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// mediaServers builds the media package's servers the player types mount.
type mediaServers struct {
	playback *media.PlaybackServer
	keypad   *media.KeypadServer
	launcher *media.ContentLauncherServer
	apps     *media.AppLauncherServer
	inputs   *media.InputsServer
	outputs  *media.OutputsServer
}

func newMediaServers(t *testing.T) mediaServers {
	t.Helper()
	p := mediaPort{}
	return mediaServers{
		playback: built(media.NewPlayback(media.PlaybackConfig{Version: versiontest.Profile(), Port: p})),
		keypad:   built(media.NewKeypad(media.KeypadConfig{Version: versiontest.Profile(), Port: p})),
		launcher: built(media.NewContentLauncher(media.ContentLauncherConfig{Version: versiontest.Profile(), Port: p, Features: launchdef.FeatureContentSearch | launchdef.FeatureUrlPlayback})),
		apps: built(media.NewAppLauncher(media.AppLauncherConfig{
			Version: versiontest.Profile(),
			Port:    p, Features: launcherdef.FeatureApplicationPlatform,
			Initial: launcherdef.State{CatalogList: []uint16{123}},
		})),
		inputs: built(media.NewInputs(media.InputsConfig{Version: versiontest.Profile(), Port: p, Initial: inputdef.State{
			InputList: []inputdef.InputInfoStruct{{Index: 1, InputType: inputdef.InputTypeHdmi, Name: "HDMI", Description: "HDMI 1"}},
		}})),
		outputs: built(media.NewOutputs(media.OutputsConfig{Version: versiontest.Profile(), Port: p, Initial: outputdef.State{
			OutputList: []outputdef.OutputInfoStruct{{Index: 1, OutputType: outputdef.OutputTypeHdmi, Name: "HDMI"}},
		}})),
	}
}

// wantServers wants the device to serve exactly these instances.
func wantServers(t *testing.T, d *Device, servers ...contract.ClusterServer) {
	t.Helper()
	for _, srv := range servers {
		if got := d.Server(srv.MatterDescribe().ID); got != srv {
			t.Errorf("cluster 0x%04X: %T, want the media server %T", srv.MatterDescribe().ID, got, srv)
		}
	}
}

// TestMediaDeviceTypesMountTheMediaServers: each of the three media device
// types (generated by script/devicegen, ADR 0022) mounts the cluster/media
// servers the host supplies as its own ([HostServer]) in place of the
// defaults — states its conditions through
// Options.Conditions as the root states its own, and assembles without a
// device-type violation (endpoint.ValidateDeviceTypes, matter.js's
// DeviceTypeConformance).
func TestMediaDeviceTypesMountTheMediaServers(t *testing.T) {
	t.Parallel()
	t.Run("CastingVideoPlayer", func(t *testing.T) {
		t.Parallel()
		s := newMediaServers(t)
		opts := testOptions("casting")
		opts.Conditions = []string{"ContentAppPlatform", "PhysicalInputs"}
		d := built(NewCastingVideoPlayer(context.Background(), opts,
			withServer(s.playback), withServer(s.keypad), withServer(s.launcher),
			withServer(s.apps), withServer(s.inputs), withServer(s.outputs)))
		wantServers(t, d.Device, s.playback, s.keypad, s.launcher, s.apps, s.inputs, s.outputs)
		if _, ok := d.Server(0x0006).(*onoff.Server); !ok {
			t.Errorf("OnOff %T, want the default onoff.Server", d.Server(0x0006))
		}
		if v := violationsOf(assemble(t, d.Device)); len(v) != 0 {
			t.Errorf("violations %v", v)
		}
	})
	t.Run("CastingVideoPlayer condition without its cluster", func(t *testing.T) {
		t.Parallel()
		s := newMediaServers(t)
		opts := testOptions("casting-bare")
		opts.Conditions = []string{"ContentAppPlatform"}
		d := built(NewCastingVideoPlayer(context.Background(), opts, withServer(s.playback), withServer(s.keypad), withServer(s.launcher)))
		if v := violationsOf(assemble(t, d.Device)); len(v) == 0 {
			t.Error("ContentAppPlatform without ApplicationLauncher: no violation")
		}
	})
	t.Run("BasicVideoPlayer", func(t *testing.T) {
		t.Parallel()
		s := newMediaServers(t)
		opts := testOptions("basic")
		opts.Conditions = []string{"PhysicalInputs"}
		d := built(NewBasicVideoPlayer(context.Background(), opts, withServer(s.playback), withServer(s.keypad), withServer(s.inputs)))
		wantServers(t, d.Device, s.playback, s.keypad, s.inputs)
		if v := violationsOf(assemble(t, d.Device)); len(v) != 0 {
			t.Errorf("violations %v", v)
		}
	})
	t.Run("ContentApp", func(t *testing.T) {
		t.Parallel()
		p := mediaPort{}
		keypad := built(media.NewKeypad(media.KeypadConfig{Version: versiontest.Profile(), Port: p}))
		apps := built(media.NewAppLauncher(media.AppLauncherConfig{Version: versiontest.Profile(), Port: p}))
		basic := built(media.NewAppBasic(media.AppBasicConfig{Version: versiontest.Profile(), Initial: media.AppBasicState{
			ApplicationName: "Example", Application: &basicdef.ApplicationStruct{CatalogVendorId: 123, ApplicationId: "exampleid"},
			ApplicationVersion: "1.0", AllowedVendorList: []datatype.VendorID{},
		}}))
		opts := testOptions("app")
		opts.Conditions = []string{"ObserverClient"}
		d := built(NewContentApp(context.Background(), opts, withServer(keypad), withServer(apps), withServer(basic), WithClientClusters(0x0510)))
		wantServers(t, d.Device, keypad, apps, basic)
		if v := violationsOf(assemble(t, d.Device)); len(v) != 0 {
			t.Errorf("violations %v", v)
		}
	})
}
