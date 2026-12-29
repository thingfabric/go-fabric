// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package controller_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/transport/route"
)

// TestControllerServesTheCameraRequestor is the one-identity flow of
// issue 410: the controller invokes ProvideOffer on a camera's
// WebRtcTransportProvider, and the camera's Answer comes back to the
// controller's own WebRtcTransportRequestor over the session the
// controller opened — RootNodeID the camera's PeerNodeID, as matter.js's
// one-node controller receives it (matterjs-server ControllerNode.ts:147,
// ControllerCommandHandler.ts:906-909 at 9df552b). connectedhomeip's
// camera-app sends it on an existing session as well
// (AttachToExistingSecureSession, OperationalSessionSetup.cpp:75-94 at
// 043d5633): of the TCP sessions with the peer, the one last heard from
// (tcpSession, src/transport/SessionManager.cpp:1413-1417 at 043d5633).
func TestControllerServesTheCameraRequestor(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{Loopback: true, Logger: testLogger(t)})
	port := &testCameraPort{offered: make(chan wpdef.OfferArgs, 1)}
	cam := newTestCamera(t, port)
	// The SDP travels over TCP: a large-message command requires it
	// (ClientInteraction.ts:1260 at 2fc8945be), and a requestor refuses one
	// on any other session (InvalidTransportType). matterjs-server runs its
	// controller with TCP (ControllerNode.ts:113-114 at 9df552b). Both take
	// both roles: the controller opens TCP for its ProvideOffer, the camera
	// for its signals once the controller's session is gone.
	dev := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{cam}, Configure: func(cfg *node.Config) {
		cfg.Network.TCP = node.TCPConfig{Incoming: true, Outgoing: true}
	}})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	cfg.Camera = &controller.CameraConfig{}
	cfg.TCP = controller.TCPConfig{Incoming: true, Outgoing: true}
	// The host's values reach the requests the controller serves (issue
	// 814): the requestor's refusal below is logged under them.
	cfg.HandlerContext = stamped
	// The controller's whole log at debug, for the lines a session leaves.
	var text lockedBuffer
	logs := newSurfaceLog(slog.New(slog.NewTextHandler(&text, &slog.HandlerOptions{Level: slog.LevelDebug})))
	cfg.Logger = slog.New(logs)
	run := func(fn func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	var c *controller.Controller
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err })
	defer run(c.Close)
	if c.CameraRequestor() == nil {
		t.Fatal("no requestor served")
	}

	signals := make(chan controller.CameraSignal, 4)
	defer c.OnCameraSignal(func(_ context.Context, s controller.CameraSignal) { signals <- s })()

	var n *client.Node
	run(func(ctx context.Context) (err error) {
		n, err = c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	})
	ep, ok := dev.EndpointOf("camera")
	if !ok {
		t.Fatal("the camera endpoint is not on the device")
	}
	var cameraNodeID datatype.NodeID
	run(func(ctx context.Context) error {
		infos, err := dev.Node().FabricInfos(ctx)
		if err != nil || len(infos) != 1 {
			return errors.New("the camera holds no fabric")
		}
		cameraNodeID = infos[0].NodeID
		return nil
	})

	// ProvideOffer: the controller is the invoker, so the camera stores
	// RootNodeID as the session's peer and the controller's endpoint as
	// its PeerEndpointId.
	usage := wpdef.StreamUsageLiveView
	origin := controller.CameraControllerEndpoint
	var session uint16
	run(func(ctx context.Context) error {
		res, err := n.Invoke(ctx, ep, wpdef.ProvideOfferRequest{WebRtcSessionId: spec.Nullable[uint16]{Null: true}, Sdp: "v=0 offer", StreamUsage: &usage, OriginatingEndpointId: &origin, VideoStreamId: &spec.Nullable[uint16]{Null: true}},
			client.InvokeOptions{})
		if err != nil {
			return err
		}
		var resp wpdef.ProvideOfferResponse
		if err := resp.DecodeTLV(res.Fields); err != nil {
			return err
		}
		session = resp.WebRtcSessionId
		return nil
	})
	offered := <-port.offered
	if offered.PeerNodeID != c.Fabric().RootNodeID {
		t.Fatalf("the camera stored peer 0x%X, want RootNodeID 0x%X", offered.PeerNodeID, c.Fabric().RootNodeID)
	}
	if offered.OriginatingEndpointID != controller.CameraControllerEndpoint {
		t.Fatalf("originating endpoint %d", offered.OriginatingEndpointID)
	}

	// Before the requestor holds the session the camera's Answer is
	// refused NOT_FOUND, and the refusal reaches the listeners (issue 464).
	provider, ok := cam.WebRtcTransportProvider().Underlying().(*camera.Provider)
	if !ok {
		t.Fatal("the device serves no camera.Provider")
	}
	run(func(ctx context.Context) error {
		if err := provider.Answer(ctx, session, "v=0 early"); err == nil {
			return errors.New("the requestor took an Answer for a session it does not hold")
		}
		return nil
	})
	if sig := awaitSignal(t, signals, "the requestor's refusal did not reach the listeners"); sig.Kind != controller.CameraSignalRefused ||
		sig.Refused != wrdef.SignalAnswer || sig.Session.Id != session || sig.Session.PeerNodeId != cameraNodeID {
		t.Fatalf("signal %+v", sig)
	}
	if got := logs.surfaces("camera.requestor.refused"); len(got) != 1 || got[0] != "matter" {
		t.Fatalf("the refusal was logged under surfaces %q, want the HandlerContext's %q", got, "matter")
	}

	// The camera service keeps the requestor's table; here the test
	// registers the session the camera will answer on.
	if err := c.CameraRequestor().UpsertSession(context.Background(), wrdef.WebRTCSessionStruct{
		Id: session, PeerNodeId: cameraNodeID, PeerEndpointId: ep, StreamUsage: wrdef.StreamUsageEnum(usage), FabricIndex: c.Fabric().FabricIndex,
		VideoStreams: &[]uint16{1}, // a session names a stream ("O.a+")
	}); err != nil {
		t.Fatal(err)
	}

	// The camera answers: its provider invokes Answer on the controller's
	// requestor over the existing session.
	run(func(ctx context.Context) error { return provider.Answer(ctx, session, "v=0 answer") })
	if sig := awaitSignal(t, signals, "the camera's Answer did not reach the controller's requestor"); sig.Kind != controller.CameraSignalAnswer || sig.SDP != "v=0 answer" || sig.Session.Id != session {
		t.Fatalf("signal %+v", sig)
	}

	// With the camera restarted — the node disabled so the registry does
	// not reopen a session to it — the camera has no session with the
	// controller and its next signal opens CASE over TCP to RootNodeID
	// from the camera node's client stack (docs/adr/0032): the site
	// answers the controller's operational record, the controller's CASE
	// responder takes the session, and the Answer arrives on it.
	// connectedhomeip looks the peer up too when it has no session to attach
	// to (LookupPeerAddress, OperationalSessionSetup.cpp:118-125 at 043d5633).
	// The provider keeps its session table across the restart, as the test
	// holds the device's servers.
	run(n.Disable)
	run(dev.Restart)
	run(func(ctx context.Context) error { return provider.Answer(ctx, session, "v=0 answer again") })
	if sig := awaitSignal(t, signals, "the camera's Answer over its own CASE session did not reach the requestor"); sig.Kind != controller.CameraSignalAnswer || sig.SDP != "v=0 answer again" {
		t.Fatalf("signal %+v", sig)
	}
	// The controller's peer set adopts the session the camera opened as it
	// is added, which may follow the Answer's delivery by a moment.
	var inbound bool
	for deadline := time.Now().Add(5 * time.Second); !inbound && time.Now().Before(deadline); {
		for _, p := range c.Peers().Peers() {
			for _, s := range p.Sessions() {
				inbound = inbound || (!c.Peers().Initiated(s) && s.Transport() == route.TransportTCP)
			}
		}
		if !inbound {
			runtime.Gosched()
		}
	}
	if !inbound {
		t.Fatal("the camera's Answer did not come over a TCP session the camera opened")
	}
	run(func(ctx context.Context) error { return provider.End(ctx, session, 1) })
	if sig := awaitSignal(t, signals, "the camera's End did not reach the controller's requestor"); sig.Kind != controller.CameraSignalEnd || sig.Reason != 1 {
		t.Fatalf("signal %+v", sig)
	}

	at := fmt.Sprintf(" endpoint=%d webrtc_session_id=%d fabric_index=%d node_id=%d peer_endpoint=%d\n",
		controller.CameraControllerEndpoint, session, c.Fabric().FabricIndex, uint64(cameraNodeID), ep)
	log := text.String()
	for _, want := range []string{
		"msg=controller.serve.endpoints endpoints=2 camera=true ota=false camera_endpoint=" + fmt.Sprintln(controller.CameraControllerEndpoint),
		"msg=camera.requestor.session_added" + at, "msg=camera.requestor.session_removed" + at,
	} {
		if strings.Count(log, want) != 1 {
			t.Errorf("%d lines %q, want 1", strings.Count(log, want), want)
		}
	}
	for _, sdp := range []string{"v=0 offer", "v=0 early", "v=0 answer"} {
		if strings.Contains(log, sdp) {
			t.Errorf("the SDP %q is in the log", sdp)
		}
	}
}

// newTestCamera is a camera device with one allocated live-view video
// stream, so that a ProvideOffer without stream ids selects it.
func newTestCamera(t *testing.T, port *testCameraPort) *device.Camera {
	t.Helper()
	usages := []csdef.StreamUsageEnum{csdef.StreamUsageLiveView}
	streams := []csdef.VideoStreamStruct{{
		VideoStreamId: 1, StreamUsage: csdef.StreamUsageLiveView, VideoCodec: csdef.VideoCodecH264,
		MinFrameRate: 15, MaxFrameRate: 30,
		MinResolution: csdef.VideoResolutionStruct{Width: 640, Height: 480}, MaxResolution: csdef.VideoResolutionStruct{Width: 1280, Height: 720},
		MinBitRate: 100_000, MaxBitRate: 2_000_000, KeyFrameInterval: 4000, // no WatermarkEnabled, OSDEnabled: neither WMARK nor OSD
	}}
	cam, err := device.NewCamera(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("camera"), Name: "Camera"},
		csdef.Declare{
			Features: csdef.FeatureVideo | csdef.FeatureAudio | csdef.FeatureSnapshot,
			Initial: csdef.Patch{
				SupportedStreamUsages: &usages, StreamUsagePriorities: &usages, AllocatedVideoStreams: &streams,
				// The state device.New requires, matter.js's corpus values
				// (StandardDeviceTypeCorpusTest.ts:132-143, :162, :166 at 2fc8945be).
				MicrophoneCapabilities: &csdef.AudioCapabilitiesStruct{
					MaxNumberOfChannels: 1, SupportedCodecs: []csdef.AudioCodecEnum{csdef.AudioCodecOpus},
					SupportedSampleRates: []uint32{48000}, SupportedBitDepths: []uint8{16},
				},
				VideoSensorParams:     &csdef.VideoSensorParamsStruct{SensorWidth: 1920, SensorHeight: 1080, MaxFps: 30},
				MinViewportResolution: &csdef.VideoResolutionStruct{Width: 640, Height: 480},
				Viewport:              &csdef.ViewportStruct{X1: 0, Y1: 0, X2: 1920, Y2: 1080},
			},
			VideoStreamPort: port, AudioStreamPort: port, SnapshotStreamPort: port, SnapshotCapturePort: port,
		},
		wpdef.Declare{ProviderPort: port},
	)
	if err != nil {
		t.Fatal(err)
	}
	return cam
}

// testCameraPort is the camera's WebRTC stack: every offer becomes a
// session; the test answers it through the provider.
type testCameraPort struct {
	offered chan wpdef.OfferArgs
}

func (p *testCameraPort) SolicitOffer(context.Context, wpdef.OfferArgs) (wpdef.WebRTCSessionStruct, bool, error) {
	return wpdef.WebRTCSessionStruct{}, false, errors.New("not offered")
}

func (p *testCameraPort) ProvideOffer(_ context.Context, args wpdef.OfferArgs) (wpdef.WebRTCSessionStruct, error) {
	p.offered <- args
	return wpdef.WebRTCSessionStruct{
		Id: args.SessionID, PeerNodeId: args.PeerNodeID, PeerEndpointId: args.OriginatingEndpointID,
		StreamUsage: args.StreamUsage, VideoStreams: args.VideoStreams, AudioStreams: args.AudioStreams, FabricIndex: args.FabricIndex,
	}, nil
}

func (p *testCameraPort) ProvideAnswer(context.Context, uint16, string) error { return nil }

func (p *testCameraPort) ProvideIceCandidates(context.Context, uint16, []wpdef.ICECandidateStruct) error {
	return nil
}

func (p *testCameraPort) EndSession(context.Context, uint16, wpdef.WebRTCEndReasonEnum) error {
	return nil
}

func (p *testCameraPort) VideoStreamAllocate(_ context.Context, args csdef.VideoStreamStruct) (uint16, error) {
	return args.VideoStreamId, nil
}

func (p *testCameraPort) VideoStreamAllocated(context.Context, csdef.VideoStreamStruct, csdef.StreamAllocationAction) {
}

func (p *testCameraPort) VideoStreamModify(context.Context, uint16, *bool, *bool) error { return nil }

func (p *testCameraPort) VideoStreamDeallocate(context.Context, uint16) error { return nil }

func (p *testCameraPort) AudioStreamAllocate(_ context.Context, args csdef.AudioStreamStruct) (uint16, error) {
	return args.AudioStreamId, nil
}

func (p *testCameraPort) AudioStreamDeallocate(context.Context, uint16) error { return nil }

func (p *testCameraPort) SnapshotStreamAllocate(_ context.Context, args csdef.SnapshotStreamStruct) (uint16, error) {
	return args.SnapshotStreamId, nil
}

func (p *testCameraPort) SnapshotStreamModify(context.Context, uint16, *bool, *bool) error {
	return nil
}

func (p *testCameraPort) SnapshotStreamDeallocate(context.Context, uint16) error { return nil }

func (p *testCameraPort) CaptureSnapshot(context.Context, *uint16, csdef.VideoResolutionStruct) (csdef.CaptureSnapshotResponse, error) {
	return csdef.CaptureSnapshotResponse{}, errors.New("no snapshot")
}

func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	if os.Getenv("GOFABRIC_TEST_LOG") == "" {
		return nil
	}
	f, err := os.Create(os.Getenv("GOFABRIC_TEST_LOG"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// awaitSignal takes the next signal, or fails with why when none comes
// within 30 seconds.
func awaitSignal(t *testing.T, signals <-chan controller.CameraSignal, why string) controller.CameraSignal {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	select {
	case sig := <-signals:
		return sig
	case <-ctx.Done():
		t.Fatal(why)
		return controller.CameraSignal{}
	}
}
