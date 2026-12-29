// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package node_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// cameraStack is the camera's WebRTC stack: it stores whatever it is
// asked (the sessions a controller opens are not this test's subject).
type cameraStack struct{}

func (cameraStack) SolicitOffer(_ context.Context, a wpdef.OfferArgs) (wpdef.WebRTCSessionStruct, bool, error) {
	return wpdef.WebRTCSessionStruct{Id: a.SessionID, PeerNodeId: a.PeerNodeID, PeerEndpointId: a.OriginatingEndpointID, FabricIndex: a.FabricIndex, StreamUsage: a.StreamUsage}, false, nil
}

func (cameraStack) ProvideOffer(_ context.Context, a wpdef.OfferArgs) (wpdef.WebRTCSessionStruct, error) {
	return wpdef.WebRTCSessionStruct{Id: a.SessionID, PeerNodeId: a.PeerNodeID, PeerEndpointId: a.OriginatingEndpointID, FabricIndex: a.FabricIndex, StreamUsage: a.StreamUsage}, nil
}

func (cameraStack) ProvideAnswer(context.Context, uint16, string) error { return nil }

func (cameraStack) ProvideIceCandidates(context.Context, uint16, []wpdef.ICECandidateStruct) error {
	return nil
}

func (cameraStack) EndSession(context.Context, uint16, wpdef.WebRTCEndReasonEnum) error { return nil }

// requestorStack records the signals the camera controller's requestor
// hands to its host.
type requestorStack struct {
	mu         sync.Mutex
	answers    []string
	candidates [][]wrdef.ICECandidateStruct
	ended      []uint8
	sessions   []wrdef.WebRTCSessionStruct
}

func (r *requestorStack) Offer(context.Context, wrdef.WebRTCSessionStruct, wrdef.OfferRequest) {}

func (r *requestorStack) Answer(_ context.Context, s wrdef.WebRTCSessionStruct, sdp string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers = append(r.answers, sdp)
	r.sessions = append(r.sessions, s)
}

func (r *requestorStack) IceCandidates(_ context.Context, _ wrdef.WebRTCSessionStruct, c []wrdef.ICECandidateStruct) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.candidates = append(r.candidates, c)
}

func (r *requestorStack) End(_ context.Context, _ wrdef.WebRTCSessionStruct, reason wrdef.WebRTCEndReasonEnum) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = append(r.ended, uint8(reason))
}

// TestCameraProviderSignalsReachTheRequestor: a camera and a camera
// controller on one controller's fabric. The camera's host registers the
// session on both sides, as the controller's ProvideOffer and the
// requestor's host would have, then the camera's Answer, IceCandidates and
// End reach the requestor's port over a CASE session the camera's node
// initiates (connectedhomeip at 043d5633: EstablishCaseSession on the
// session's ScopedNodeId, webrtc-provider-manager.cpp:1029-1043, and the
// command at originatingEndpointId, as SendEndCommand,
// webrtc-provider-manager.cpp:1434-1462). The signals are Large Message
// commands, so the session runs over TCP: both nodes take the TCP roles,
// on a loopback site (docs/adr/0032). The requestor's Operate entry is the
// one the node installs (webrtc_requestor_acl.go).
func TestCameraProviderSignalsReachTheRequestor(t *testing.T) {
	site := tcpSite(t)
	ctx := parityCtx(t)
	cam, err := device.NewCamera(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("cam:1"), Name: "cam"}, wpdef.Declare{ProviderPort: cameraStack{}}, cameraRequired())
	if err != nil {
		t.Fatal(err)
	}
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{cam}, Configure: withTCP}})
	stack := &requestorStack{}
	ctl, err := device.NewCameraController(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("ctl:1"), Name: "ctl"}, wrdef.Declare{RequestorPort: stack})
	if err != nil {
		t.Fatal(err)
	}
	ctlDev := site.AddDevice(fabrictest.Topology{
		Bridged: []node.Endpoint{ctl},
		// The requestor's ACL entry is written only for a fabric the host
		// grants ([node.WebRTCRequestorConfig].GrantFabric).
		Configure: func(cfg *node.Config) {
			cfg.WebRTCRequestor = &node.WebRTCRequestorConfig{GrantFabric: func(node.FabricInfo) bool { return true }}
			withTCP(cfg)
		},
	})
	if _, err := pair.Controller.Commission(ctx, ctlDev, fabrictest.CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	camEp, ok := pair.Device.EndpointOf("cam:1")
	if !ok {
		t.Fatal("the camera has no endpoint")
	}
	ctlEp, ok := ctlDev.EndpointOf("ctl:1")
	if !ok {
		t.Fatal("the camera controller has no endpoint")
	}
	camFabric := oneFabric(t, pair.Device)
	ctlFabric := oneFabric(t, ctlDev)
	prov, ok := cam.Server(wpdef.ClusterID).(*camera.Provider)
	if !ok {
		t.Fatalf("the camera's WebRtcTransportProvider is %T", cam.Server(wpdef.ClusterID))
	}
	req, ok := ctl.Server(wrdef.ClusterID).(*camera.Requestor)
	if !ok {
		t.Fatalf("the controller's WebRtcTransportRequestor is %T", ctl.Server(wrdef.ClusterID))
	}

	// The node attached its connector at Start: an unknown session is
	// refused as such, not for the missing connector.
	if err := prov.Answer(ctx, 9, "v=0"); !errors.Is(err, camera.ErrUnknownSession) {
		t.Fatalf("Answer for an unknown session: %v", err)
	}

	// The session, registered on both sides by the hosts.
	if err := prov.UpsertSession(context.Background(), wpdef.WebRTCSessionStruct{
		Id: 1, PeerNodeId: ctlFabric.NodeID, PeerEndpointId: ctlEp, FabricIndex: camFabric.FabricIndex, StreamUsage: wpdef.StreamUsageLiveView,
		VideoStreams: &[]uint16{1}, // a session names a stream ("O.a+")
	}); err != nil {
		t.Fatal(err)
	}
	if err := req.UpsertSession(context.Background(), wrdef.WebRTCSessionStruct{
		Id: 1, PeerNodeId: camFabric.NodeID, PeerEndpointId: camEp, FabricIndex: ctlFabric.FabricIndex, StreamUsage: wrdef.StreamUsageLiveView,
		VideoStreams: &[]uint16{1}, // a session names a stream ("O.a+")
	}); err != nil {
		t.Fatal(err)
	}

	run := func(what string, fn func(ctx context.Context) error) {
		t.Helper()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	run("Answer", func(ctx context.Context) error { return prov.Answer(ctx, 1, "v=0 answer") })
	candidates := []wpdef.ICECandidateStruct{{Candidate: "candidate:1 1 udp 1 192.0.2.1 5000 typ host"}}
	run("IceCandidates", func(ctx context.Context) error { return prov.IceCandidates(ctx, 1, candidates) })
	run("End", func(ctx context.Context) error { return prov.End(ctx, 1, 6) })

	stack.mu.Lock()
	defer stack.mu.Unlock()
	if len(stack.answers) != 1 || stack.answers[0] != "v=0 answer" {
		t.Fatalf("the requestor's answers: %q", stack.answers)
	}
	if s := stack.sessions[0]; s.Id != 1 || s.PeerNodeId != camFabric.NodeID || s.FabricIndex != ctlFabric.FabricIndex {
		t.Fatalf("the requestor matched session %+v", s)
	}
	if len(stack.candidates) != 1 || len(stack.candidates[0]) != 1 || stack.candidates[0][0].Candidate != candidates[0].Candidate {
		t.Fatalf("the requestor's candidates: %+v", stack.candidates)
	}
	if len(stack.ended) != 1 || stack.ended[0] != 6 {
		t.Fatalf("the requestor's ends: %v", stack.ended)
	}
	if n := len(prov.Sessions()); n != 0 {
		t.Fatalf("the camera holds %d sessions after End", n)
	}
	if n := len(req.Sessions()); n != 0 {
		t.Fatalf("the requestor holds %d sessions after End", n)
	}
}

// TestCameraProviderLargeSignalOverTCP: an answer larger than one UDP
// message (1500 bytes of SDP; 1280 - 48 bytes less the 54-byte message
// overhead fit one) reaches the requestor: the signal is a Large Message
// command and goes over TCP (connectedhomeip sends its signals with
// TransportPayloadCapability::kLargePayload,
// webrtc-provider-manager.cpp:1029-1043 at 043d5633). Without TCP the camera
// refuses it before sending (TestPeerPathWithoutTCPRefusesTheSignal).
func TestCameraProviderLargeSignalOverTCP(t *testing.T) {
	site := tcpSite(t)
	ctx := parityCtx(t)
	cam, err := device.NewCamera(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("cam:1"), Name: "cam"}, wpdef.Declare{ProviderPort: cameraStack{}}, cameraRequired())
	if err != nil {
		t.Fatal(err)
	}
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{cam}, Configure: withTCP}})
	stack := &requestorStack{}
	ctl, err := device.NewCameraController(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("ctl:1"), Name: "ctl"}, wrdef.Declare{RequestorPort: stack})
	if err != nil {
		t.Fatal(err)
	}
	ctlDev := site.AddDevice(fabrictest.Topology{
		Bridged: []node.Endpoint{ctl},
		// The requestor's ACL entry is written only for a fabric the host
		// grants ([node.WebRTCRequestorConfig].GrantFabric).
		Configure: func(cfg *node.Config) {
			cfg.WebRTCRequestor = &node.WebRTCRequestorConfig{GrantFabric: func(node.FabricInfo) bool { return true }}
			withTCP(cfg)
		},
	})
	if _, err := pair.Controller.Commission(ctx, ctlDev, fabrictest.CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	ctlEp, _ := ctlDev.EndpointOf("ctl:1")
	camEp, _ := pair.Device.EndpointOf("cam:1")
	camFabric, ctlFabric := oneFabric(t, pair.Device), oneFabric(t, ctlDev)
	prov := cam.Server(wpdef.ClusterID).(*camera.Provider)
	if err := prov.UpsertSession(context.Background(), wpdef.WebRTCSessionStruct{
		Id: 1, PeerNodeId: ctlFabric.NodeID, PeerEndpointId: ctlEp, FabricIndex: camFabric.FabricIndex, StreamUsage: wpdef.StreamUsageLiveView,
		VideoStreams: &[]uint16{1}, // a session names a stream ("O.a+")
	}); err != nil {
		t.Fatal(err)
	}
	req := ctl.Server(wrdef.ClusterID).(*camera.Requestor)
	if err := req.UpsertSession(context.Background(), wrdef.WebRTCSessionStruct{
		Id: 1, PeerNodeId: camFabric.NodeID, PeerEndpointId: camEp, FabricIndex: ctlFabric.FabricIndex, StreamUsage: wrdef.StreamUsageLiveView,
		VideoStreams: &[]uint16{1}, // a session names a stream ("O.a+")
	}); err != nil {
		t.Fatal(err)
	}
	// 1500 bytes of SDP: more than a UDP message carries.
	sdp := strings.Repeat("a=candidate:0123456789 ", 66)
	if err := site.Run(ctx, func(ctx context.Context) error { return prov.Answer(ctx, 1, sdp) }); err != nil {
		t.Fatalf("a %d-byte answer over TCP: %v", len(sdp), err)
	}
	stack.mu.Lock()
	defer stack.mu.Unlock()
	if len(stack.answers) != 1 || stack.answers[0] != sdp {
		t.Fatalf("the requestor received %d answers", len(stack.answers))
	}
}

// tcpSite is a quiet loopback site: TCP runs over kernel sockets.
func tcpSite(t *testing.T) *fabrictest.Site {
	t.Helper()
	holdSite(t)
	return fabrictest.NewSite(t, fabrictest.Options{Loopback: true, Logger: slog.New(slog.DiscardHandler)})
}

// withTCP gives a node both TCP roles.
func withTCP(cfg *node.Config) { cfg.Network.TCP = node.TCPConfig{Incoming: true, Outgoing: true} }

// oneFabric is the device's one fabric.
func oneFabric(t *testing.T, d *fabrictest.Device) node.FabricInfo {
	t.Helper()
	fabrics, err := d.Node().FabricInfos(parityCtx(t))
	if err != nil || len(fabrics) != 1 {
		t.Fatalf("fabrics %v, %v", fabrics, err)
	}
	return fabrics[0]
}
