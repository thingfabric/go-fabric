// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	cameraavstreammanagement "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// deviceTypeCamera is the Camera device type (schema/devicetypes.go: 0x0142).
const deviceTypeCamera = 0x0142

// refusingCameraStack is a camera's WebRTC stack that cannot produce an
// offer of its own (a relay that takes the client's offer only) and says
// so with the facade's status type.
type refusingCameraStack struct {
	cameraStack
	err error
}

func (r refusingCameraStack) SolicitOffer(context.Context, wpdef.OfferArgs) (wpdef.WebRTCSessionStruct, bool, error) {
	return wpdef.WebRTCSessionStruct{}, false, r.err
}

// liveViewStreams is a camera with one allocated live-view video stream,
// so an offer for LiveView passes the provider's checks and reaches the
// port.
type liveViewStreams struct{}

func (liveViewStreams) VideoStreams() []cameraavstreammanagement.VideoStreamStruct {
	return []cameraavstreammanagement.VideoStreamStruct{{VideoStreamId: 1, StreamUsage: cameraavstreammanagement.StreamUsageEnum(wpdef.StreamUsageLiveView), KeyFrameInterval: 1000}}
}
func (liveViewStreams) AudioStreams() []cameraavstreammanagement.AudioStreamStruct { return nil }
func (liveViewStreams) StreamUsagePriorities() []cameraavstreammanagement.StreamUsageEnum {
	return []cameraavstreammanagement.StreamUsageEnum{cameraavstreammanagement.StreamUsageEnum(wpdef.StreamUsageLiveView)}
}

func (liveViewStreams) SupportedStreamUsages() []cameraavstreammanagement.StreamUsageEnum {
	return []cameraavstreammanagement.StreamUsageEnum{cameraavstreammanagement.StreamUsageEnum(wpdef.StreamUsageLiveView)}
}

func (liveViewStreams) PrivacyModes() (hard, softRecording, softLivestream bool) {
	return false, false, false
}

// TestCameraProviderPortStatusReachesController (#356): a ProviderPort's
// contract.StatusError reaches the controller as that status — the
// server passes it through and the dispatcher answers it — where before
// only an im.StatusCodeError did and the facade's status answered FAILURE.
// The provider's commands are large messages a controller sends over TCP
// only, so the site runs on loopback sockets with TCP on both sides (as
// cluster/camera's requestor tests do).
func TestCameraProviderPortStatusReachesController(t *testing.T) {
	holdSite(t)
	site := fabrictest.NewSite(t, fabrictest.Options{Loopback: true, Logger: slog.New(slog.DiscardHandler)})
	ctx := parityCtx(t)
	stack := refusingCameraStack{err: contract.StatusError{Status: contract.StatusInvalidInState, Message: "the relay takes the client's offer only"}}
	prov, err := camera.NewProvider(camera.ProviderConfig{Version: versiontest.Profile(), Port: stack, Streams: liveViewStreams{}})
	if err != nil {
		t.Fatal(err)
	}
	pair := site.CommissionedPair(fabrictest.PairOptions{
		Device: fabrictest.Topology{
			Bridged:   []node.Endpoint{fabrictest.Endpoint("cam", deviceTypeCamera, prov)},
			Configure: func(cfg *node.Config) { cfg.Network.TCP = node.TCPConfig{Incoming: true, Outgoing: true} },
		},
		Controller: fabrictest.ControllerOptions{TCP: controller.TCPConfig{Outgoing: true}},
	})
	ep, ok := pair.Device.EndpointOf("cam")
	if !ok {
		t.Fatal("no camera endpoint")
	}
	null := spec.NullOf[uint16]()
	_, err = fabrictest.Invoke(ctx, pair, ep, wpdef.SolicitOfferRequest{StreamUsage: wpdef.StreamUsageLiveView, OriginatingEndpointId: 1, VideoStreamId: &null})
	var se *client.StatusError
	if !errors.As(err, &se) || se.Status != contract.StatusInvalidInState {
		t.Fatalf("SolicitOffer refused by the port with INVALID_IN_STATE: %v", err)
	}
	if n := len(prov.Sessions()); n != 0 {
		t.Fatalf("%d sessions stored after the port refused", n)
	}
}
