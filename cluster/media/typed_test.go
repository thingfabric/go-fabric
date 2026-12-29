// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// server is an origin audit's constructor: a fresh server per case from
// newServer, or tb fails.
func server(newServer func() (contract.ClusterServer, error)) func(tb testing.TB) contract.ClusterServer {
	return func(tb testing.TB) contract.ClusterServer {
		tb.Helper()
		srv, err := newServer()
		if err != nil {
			tb.Fatal(err)
		}
		return srv
	}
}

// act is an origin case's action that fails tb on err.
func act(fn func(srv contract.ClusterServer) error) func(tb testing.TB, srv contract.ClusterServer) {
	return func(tb testing.TB, srv contract.ClusterServer) {
		tb.Helper()
		if err := fn(srv); err != nil {
			tb.Fatal(err)
		}
	}
}

// invokeOK invokes cmdID with fields on srv.
func invokeOK(cmdID datatype.CommandID, fields any) func(tb testing.TB, srv contract.ClusterServer) {
	return act(func(srv contract.ClusterServer) error {
		_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmdID, fields)
		return err
	})
}

// refusedWrite is the controller-write row of a cluster without a writable
// attribute: the write of attrID is refused and changes nothing.
func refusedWrite(attrID datatype.AttributeID, value any) spectest.OriginCase {
	return spectest.OriginCase{Name: "controller write", Act: func(tb testing.TB, srv contract.ClusterServer) {
		tb.Helper()
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID, value); err == nil {
			tb.Fatalf("a write of the read-only attribute 0x%04X succeeded", attrID)
		}
	}}
}

// protocols is a ContentLauncher whose LaunchURL moves
// SupportedStreamingProtocols, so the command's change can be audited.
type protocols struct{ launcher }

func (p *protocols) LaunchURL(ctx context.Context, st *launchdef.State, req launchdef.LaunchUrlRequest) (launchdef.LauncherResponse, error) {
	st.SupportedStreamingProtocols = launchdef.SupportedProtocolsHls
	return p.launcher.LaunchURL(ctx, st, req)
}

// TestChangesOrigin is the origin audit of the media servers: a host's
// typed Set reports OriginHostSet, a command's change OriginCommand, and a
// controller's write — no media attribute is writable — nothing; a server
// without attributes reports nothing at all.
func TestChangesOrigin(t *testing.T) {
	t.Parallel()
	paused := mpdef.PlaybackStatePaused
	t.Run("MediaPlayback", func(t *testing.T) {
		t.Parallel()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) {
			return media.NewPlayback(media.PlaybackConfig{Version: versiontest.Profile(), Port: &basicTransport{}})
		}),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[mpdef.Server](srv).Set(context.Background(), mpdef.Patch{CurrentState: &paused})
			})},
			spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: invokeOK(mpdef.CmdPause, mpdef.PauseRequest{})},
			refusedWrite(mpdef.AttrCurrentState, uint8(1)),
		)
	})
	hls := launchdef.SupportedProtocolsHls
	t.Run("ContentLauncher", func(t *testing.T) {
		t.Parallel()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) {
			return media.NewContentLauncher(media.ContentLauncherConfig{Version: versiontest.Profile(), Port: &protocols{}, Features: launchdef.FeatureUrlPlayback})
		}),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[launchdef.Server](srv).Set(context.Background(), launchdef.Patch{SupportedStreamingProtocols: &hls})
			})},
			spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: invokeOK(launchdef.CmdLaunchUrl, launchdef.LaunchUrlRequest{ContentUrl: "https://example"})},
			refusedWrite(launchdef.AttrSupportedStreamingProtocols, uint32(1)),
		)
	})
	catalogs := []uint16{123, 456}
	exampleApp := &launcherdef.ApplicationStruct{CatalogVendorId: 123, ApplicationId: "exampleid"}
	t.Run("ApplicationLauncher", func(t *testing.T) {
		t.Parallel()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) {
			return media.NewAppLauncher(media.AppLauncherConfig{
				Version: versiontest.Profile(),
				Port:    &platform{app: newApp(t)}, Features: launcherdef.FeatureApplicationPlatform,
				Attributes: []datatype.AttributeID{launcherdef.AttrCurrentApp}, Initial: launcherdef.State{CatalogList: []uint16{123}},
			})
		}),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[launcherdef.Server](srv).Set(context.Background(), launcherdef.Patch{CatalogList: &catalogs})
			})},
			spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: invokeOK(launcherdef.CmdLaunchApp, launcherdef.LaunchAppRequest{Application: exampleApp})},
			refusedWrite(launcherdef.AttrCatalogList, []uint16{1}),
		)
	})
	hidden := basicdef.ApplicationStatusActiveHidden
	t.Run("ApplicationBasic", func(t *testing.T) {
		t.Parallel()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) { return newApp(t), nil }),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[basicdef.Server](srv).Set(context.Background(), basicdef.Patch{Status: &hidden})
			})},
			refusedWrite(basicdef.AttrStatus, uint8(1)),
		)
	})
	two := uint8(2)
	t.Run("MediaInput", func(t *testing.T) {
		t.Parallel()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) {
			return media.NewInputs(media.InputsConfig{Version: versiontest.Profile(), Port: &inputs{}, Initial: inputdef.State{
				InputList: []inputdef.InputInfoStruct{{Index: 1, Name: "HDMI"}, {Index: 2, Name: "HDMI"}}, CurrentInput: 1,
			}})
		}),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[inputdef.Server](srv).Set(context.Background(), inputdef.Patch{CurrentInput: &two})
			})},
			spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: invokeOK(inputdef.CmdSelectInput, inputdef.SelectInputRequest{Index: 2})},
			refusedWrite(inputdef.AttrCurrentInput, uint8(2)),
		)
	})
	t.Run("AudioOutput", func(t *testing.T) {
		t.Parallel()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) {
			return media.NewOutputs(media.OutputsConfig{Version: versiontest.Profile(), Port: &outputs{}, Initial: outputdef.State{OutputList: hdmiOutputs(), CurrentOutput: 1}})
		}),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[outputdef.Server](srv).Set(context.Background(), outputdef.Patch{CurrentOutput: &two})
			})},
			spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: invokeOK(outputdef.CmdSelectOutput, outputdef.SelectOutputRequest{Index: 2})},
			refusedWrite(outputdef.AttrCurrentOutput, uint8(2)),
		)
	})
	t.Run("Channel", func(t *testing.T) {
		t.Parallel()
		list := channels()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) {
			return media.NewChannels(media.ChannelsConfig{
				Version: versiontest.Profile(),
				Port:    &tuner{}, Features: channeldef.FeatureChannelList, Attributes: []datatype.AttributeID{channeldef.AttrCurrentChannel},
				Initial: channeldef.State{ChannelList: list, CurrentChannel: &list[0]},
			})
		}),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[channeldef.Server](srv).Set(context.Background(), channeldef.Patch{CurrentChannel: new(spec.ValueOf(list[1]))})
			})},
			spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: invokeOK(channeldef.CmdSkipChannel, channeldef.SkipChannelRequest{Count: 1})},
			refusedWrite(channeldef.AttrChannelList, []channeldef.ChannelInfoStruct{}),
		)
	})
	t.Run("TargetNavigator", func(t *testing.T) {
		t.Parallel()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) { return newTargets(t), nil }),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[targetdef.Server](srv).Set(context.Background(), targetdef.Patch{CurrentTarget: &two})
			})},
			spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: invokeOK(targetdef.CmdNavigateTarget, targetdef.NavigateTargetRequest{Target: 1})},
			refusedWrite(targetdef.AttrCurrentTarget, uint8(1)),
		)
	})
	mac := "02005E102002"
	t.Run("WakeOnLan", func(t *testing.T) {
		t.Parallel()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) {
			return media.NewWakeOnLan(media.WakeOnLanConfig{Version: versiontest.Profile(), Attributes: []datatype.AttributeID{woldef.AttrMacAddress}})
		}),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[woldef.Server](srv).Set(context.Background(), woldef.Patch{MacAddress: &mac})
			})},
			refusedWrite(woldef.AttrMacAddress, mac),
		)
	})
	on := true
	t.Run("ContentControl", func(t *testing.T) {
		t.Parallel()
		spectest.CheckOrigins(t, server(func() (contract.ClusterServer, error) {
			return media.NewContentControl(media.ContentControlConfig{Version: versiontest.Profile(), Port: &onOffParental{}})
		}),
			spectest.OriginCase{Name: "host set", Want: contract.OriginHostSet, Act: act(func(srv contract.ClusterServer) error {
				return wrapseam.Wrap[ccdef.Server](srv).Set(context.Background(), ccdef.Patch{Enabled: &on})
			})},
			spectest.OriginCase{Name: "command", Want: contract.OriginCommand, Act: invokeOK(ccdef.CmdEnable, ccdef.EnableRequest{})},
			refusedWrite(ccdef.AttrEnabled, true),
		)
	})
	// The servers without attributes: neither a command nor anything else
	// reports a change.
	for name, tc := range map[string]struct {
		srv   func(tb testing.TB) contract.ClusterServer
		cmdID datatype.CommandID
		req   any
	}{
		"KeypadInput": {server(func() (contract.ClusterServer, error) {
			return media.NewKeypad(media.KeypadConfig{Version: versiontest.Profile(), Port: &keypad{}})
		}), keypaddef.CmdSendKey, keypaddef.SendKeyRequest{KeyCode: keypaddef.CecKeyCodeUp}},
		"LowPower": {server(func() (contract.ClusterServer, error) {
			return media.NewLowPower(media.LowPowerConfig{Version: versiontest.Profile(), Port: &sleeper{}})
		}), lowpowerdef.CmdSleep, lowpowerdef.SleepRequest{}},
		"AccountLogin": {server(func() (contract.ClusterServer, error) {
			return media.NewAccountLogin(media.AccountLoginConfig{Version: versiontest.Profile(), Port: &login{}})
		}), logindef.CmdLogout, logindef.LogoutRequest{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spectest.CheckOrigins(t, tc.srv, spectest.OriginCase{Name: "command", Act: func(tb testing.TB, srv contract.ClusterServer) {
				tb.Helper()
				_, _ = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmdID, tc.req)
			}})
		})
	}
}

// newTargets is a TargetNavigator over targets with two targets, none
// current.
func newTargets(tb testing.TB) *media.TargetsServer {
	tb.Helper()
	srv, err := media.NewTargets(media.TargetsConfig{
		Version: versiontest.Profile(),
		Port:    targets{}, Attributes: []datatype.AttributeID{targetdef.AttrCurrentTarget},
		Initial: targetdef.State{
			TargetList:    []targetdef.TargetInfoStruct{{Identifier: 1, Name: "home"}, {Identifier: 2, Name: "settings"}},
			CurrentTarget: 0xFF,
		},
	})
	if err != nil {
		tb.Fatal(err)
	}
	return srv
}

// TestTypedSetReachesCommands: a host's typed Set is the state the next
// command is handed — a target the Set adds is navigable, and the
// command's commit keeps the Set's list rather than the state before it.
func TestTypedSetReachesCommands(t *testing.T) {
	t.Parallel()
	srv := newTargets(t)
	list := []targetdef.TargetInfoStruct{{Identifier: 1, Name: "home"}, {Identifier: 2, Name: "settings"}, {Identifier: 3, Name: "guide"}}
	if err := wrapseam.Wrap[targetdef.Server](srv).Set(context.Background(), targetdef.Patch{TargetList: &list}); err != nil {
		t.Fatal(err)
	}
	resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), targetdef.CmdNavigateTarget, targetdef.NavigateTargetRequest{Target: 3})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := resp.(targetdef.NavigateTargetResponse); r.Status != targetdef.StatusSuccess {
		t.Errorf("NavigateTarget 3 after the Set: %+v, want Success", resp)
	}
	st := wrapseam.Wrap[targetdef.Server](srv).Get(context.Background())
	if st.CurrentTarget != 3 || len(st.TargetList) != 3 {
		t.Errorf("state after the command: %+v", st)
	}
	if got := srv.State(context.Background()); got.CurrentTarget != 3 || len(got.TargetList) != 3 {
		t.Errorf("State() after the command: %+v", got)
	}
}
