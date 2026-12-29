// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"log/slog"
	"math"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	avdef "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	chimedef "thingfabric.dev/go-fabric/cluster/spec/chime"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/surface"
)

// The camera simulation's behaviours (camera.go) against connectedhomeip's
// camera-app at the harness pin 043d5633, driven through the cluster
// servers' commands, the ports and the app pipe; the timers run on a fake
// clock.

// simEvent is an event a camera server emitted.
type simEvent struct {
	cluster datatype.ClusterID
	event   datatype.EventID
	data    any
}

// simEvents records the events of the servers it is the emitter of.
type simEvents struct{ ch chan simEvent }

func (r *simEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, data any, _ contract.EventPriority) {
	r.ch <- simEvent{cluster, event, data}
}

// next waits for the next event; the push transports' events are emitted
// from their own goroutine (camera.go beginTransport, endTransport).
func (r *simEvents) next(t *testing.T) simEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	select {
	case e := <-r.ch:
		return e
	case <-ctx.Done():
		t.Fatal("no event")
		return simEvent{}
	}
}

// none asserts that no event is pending once the goroutines the last step
// started had their chance to run.
func (r *simEvents) none(t *testing.T) {
	t.Helper()
	for range 64 {
		runtime.Gosched()
	}
	select {
	case e := <-r.ch:
		t.Fatalf("unexpected event 0x%02X of cluster 0x%04X: %+v", e.event, e.cluster, e.data)
	default:
	}
}

// simCamera is a built camera simulation on a fake clock whose servers
// emit into the returned recorder.
func simCamera(t *testing.T, opts cameraOptions, edit ...func(*demoCamera)) (*demoCamera, *clocktest.Fake, *simEvents) {
	t.Helper()
	c := newDemoCamera(surface.Policies{Version: surface.Matter16}, opts, slog.New(slog.DiscardHandler))
	fake := clocktest.New(time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC))
	c.clk = fake
	for _, e := range edit {
		e(c)
	}
	if _, err := c.devices(t.Context()); err != nil {
		t.Fatal(err)
	}
	rec := &simEvents{ch: make(chan simEvent, 64)}
	for _, srv := range []contract.ClusterServer{c.camera.ZoneManagement().Underlying(), c.camera.PushAvStreamTransport().Underlying()} {
		srv.(contract.EventReceiver).SetMatterEventEmitter(rec)
		srv.(contract.EndpointReceiver).SetEndpoint(1) // mounted, as the bridge mounts it
	}
	return c, fake, rec
}

// simPeer is an invoke from node 0x55 on fabric 1.
func simPeer() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x55})
}

// simInvoke invokes a command on a camera server and returns its response
// and status.
func simInvoke(srv contract.ClusterServer, cmdID datatype.CommandID, req any) (any, contract.Status) {
	resp, err := srv.MatterInvoke(simPeer(), cmdID, req)
	return resp, specserver.StatusOf(err)
}

func wantStatus(t *testing.T, what string, err error, want contract.Status) {
	t.Helper()
	if got := specserver.StatusOf(err); got != want {
		t.Fatalf("%s: status %v (%v), want %v", what, got, err, want)
	}
}

// simVideoRequest asks for a stream inside the camera-app's stream 1
// (640x360 to 720p, 15 to 60 fps; camera-device.cpp InitializeVideoStreams).
func simVideoRequest() csdef.VideoStreamAllocateRequest {
	off := false
	return csdef.VideoStreamAllocateRequest{
		WatermarkEnabled: &off, OsdEnabled: &off,
		StreamUsage: csdef.StreamUsageLiveView, VideoCodec: csdef.VideoCodecH264, MinFrameRate: 30, MaxFrameRate: 30,
		MinResolution: csdef.VideoResolutionStruct{Width: 640, Height: 480}, MaxResolution: csdef.VideoResolutionStruct{Width: 1280, Height: 720},
		MinBitRate: camMinBitRate, MaxBitRate: camMaxBitRate, KeyFrameInterval: camKeyFrameInterval,
	}
}

// TestCameraSimVideoStreams: the stream management's video allocation
// through the server.
func TestCameraSimVideoStreams(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	avsm := c.camera.CameraAvStreamManagement().Underlying()
	ctx := context.Background()

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:388-413 at 043d5633:
	// an unused compatible stream is allocated, its viewport the camera's
	// (:405), and DPTZ learns of it (:408).
	resp, status := simInvoke(avsm, csdef.CmdVideoStreamAllocate, simVideoRequest())
	if status != contract.StatusSuccess {
		t.Fatalf("VideoStreamAllocate: %v", status)
	}
	if id := resp.(csdef.VideoStreamAllocateResponse).VideoStreamId; id != 1 {
		t.Fatalf("VideoStreamAllocate = stream %d, want the camera-app's stream 1", id)
	}
	if got := c.videos[0].viewport; got != (avdef.ViewportStruct{X2: camMaxWidth, Y2: camMaxHeight}) {
		t.Fatalf("the new stream's viewport = %+v, want the camera's", got)
	}
	if dptz := c.camera.CameraAvSettingsUserLevelManagement().Get(ctx).DptzStreams; len(dptz) != 1 || dptz[0].VideoStreamId != 1 {
		t.Fatalf("DptzStreams after the allocation = %+v, want stream 1", dptz)
	}

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:377-386 at 043d5633:
	// the same request reuses the allocated stream.
	if resp, status := simInvoke(avsm, csdef.CmdVideoStreamAllocate, simVideoRequest()); status != contract.StatusSuccess || resp.(csdef.VideoStreamAllocateResponse).VideoStreamId != 1 {
		t.Fatalf("a second VideoStreamAllocate = %v, %v; want stream 1 reused", resp, status)
	}

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:393-400 at 043d5633:
	// a 1080p stream needs a second encoder, the camera has one
	// (camera-device.h kMaxConcurrentEncoders).
	hd := camVideo(0, cam60fps, camMaxVideoFrameRate, cam720Width, cam720Height, camMaxWidth, camMaxHeight)
	_, err := camVideoPort{c}.VideoStreamAllocate(ctx, hd)
	wantStatus(t, "a second encoder", err, contract.StatusResourceExhausted)

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:372-375 at 043d5633.
	av1 := hd
	av1.VideoCodec = csdef.VideoCodecAv1
	_, err = camVideoPort{c}.VideoStreamAllocate(ctx, av1)
	wantStatus(t, "an AV1 stream", err, contract.StatusDynamicConstraintError)

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:473-498 at 043d5633:
	// only an allocated stream is modified.
	wantStatus(t, "VideoStreamModify of stream 1", camVideoPort{c}.VideoStreamModify(ctx, 1, nil, nil), contract.StatusSuccess)
	wantStatus(t, "VideoStreamModify of stream 2", camVideoPort{c}.VideoStreamModify(ctx, 2, nil, nil), contract.StatusNotFound)

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:500-521 at 043d5633:
	// the deallocation frees the stream and leaves DPTZ (:512); a second
	// one finds nothing.
	if _, status := simInvoke(avsm, csdef.CmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: 1}); status != contract.StatusSuccess {
		t.Fatalf("VideoStreamDeallocate: %v", status)
	}
	if c.videos[0].allocated {
		t.Fatal("stream 1 is still allocated")
	}
	if dptz := c.camera.CameraAvSettingsUserLevelManagement().Get(ctx).DptzStreams; len(dptz) != 0 {
		t.Fatalf("DptzStreams after the deallocation = %+v, want none", dptz)
	}
	wantStatus(t, "a second deallocation", camVideoPort{c}.VideoStreamDeallocate(ctx, 1), contract.StatusNotFound)
}

// TestCameraSimAudioAndSnapshotStreams: the audio and snapshot allocation.
func TestCameraSimAudioAndSnapshotStreams(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	avsm := c.camera.CameraAvStreamManagement().Underlying()
	ctx := context.Background()

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:523-551 at 043d5633:
	// the first compatible stream, allocated or not, else
	// DYNAMIC_CONSTRAINT_ERROR.
	mono := csdef.AudioStreamAllocateRequest{StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus, ChannelCount: 1, SampleRate: 48000, BitRate: 20000, BitDepth: 24}
	resp, status := simInvoke(avsm, csdef.CmdAudioStreamAllocate, mono)
	if status != contract.StatusSuccess || resp.(csdef.AudioStreamAllocateResponse).AudioStreamId != 1 {
		t.Fatalf("AudioStreamAllocate = %v, %v; want stream 1", resp, status)
	}
	if id, err := (camAudioPort{c}).AudioStreamAllocate(ctx, csdef.AudioStreamStruct{AudioCodec: csdef.AudioCodecOpus, ChannelCount: 2, SampleRate: 48000, BitDepth: 24}); err != nil || id != 2 {
		t.Fatalf("a stereo stream = %d, %v; want stream 2", id, err)
	}
	_, err := camAudioPort{c}.AudioStreamAllocate(ctx, csdef.AudioStreamStruct{AudioCodec: csdef.AudioCodecAacLc, ChannelCount: 1, SampleRate: 48000, BitDepth: 24})
	wantStatus(t, "an AAC stream", err, contract.StatusDynamicConstraintError)
	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:553-571 at 043d5633.
	wantStatus(t, "AudioStreamDeallocate", camAudioPort{c}.AudioStreamDeallocate(ctx, 2), contract.StatusSuccess)
	wantStatus(t, "a second AudioStreamDeallocate", camAudioPort{c}.AudioStreamDeallocate(ctx, 2), contract.StatusNotFound)

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:573-673 at 043d5633:
	// a compatible request reuses or makes a stream (AllocateSnapshotStream:
	// the next id after the camera-app's stream 0), an incompatible one is
	// DYNAMIC_CONSTRAINT_ERROR.
	off := false
	snap := csdef.SnapshotStreamAllocateRequest{
		WatermarkEnabled: &off, OsdEnabled: &off,
		ImageCodec: csdef.ImageCodecJpeg, MaxFrameRate: camSnapshotFrameRate, Quality: 90,
		MinResolution: csdef.VideoResolutionStruct{Width: camMinWidth, Height: camMinHeight}, MaxResolution: csdef.VideoResolutionStruct{Width: camMinWidth, Height: camMinHeight},
	}
	resp, status = simInvoke(avsm, csdef.CmdSnapshotStreamAllocate, snap)
	if status != contract.StatusSuccess || resp.(csdef.SnapshotStreamAllocateResponse).SnapshotStreamId != 1 {
		t.Fatalf("SnapshotStreamAllocate = %v, %v; want stream 1", resp, status)
	}
	if resp, status := simInvoke(avsm, csdef.CmdSnapshotStreamAllocate, snap); status != contract.StatusSuccess || resp.(csdef.SnapshotStreamAllocateResponse).SnapshotStreamId != 1 {
		t.Fatalf("the same SnapshotStreamAllocate = %v, %v; want stream 1 reused", resp, status)
	}
	slow := csdef.SnapshotStreamStruct{ImageCodec: csdef.ImageCodecJpeg, FrameRate: 10, MinResolution: snap.MinResolution, MaxResolution: snap.MaxResolution}
	_, err = camSnapshotPort{c}.SnapshotStreamAllocate(ctx, slow)
	wantStatus(t, "a 10 fps snapshot stream", err, contract.StatusDynamicConstraintError)
	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:647-662 at 043d5633:
	// a stream of encoded pixels from a hardware encoder is allocated while
	// the camera's one encoder is free.
	encoded := csdef.SnapshotStreamStruct{
		ImageCodec: csdef.ImageCodecJpeg, FrameRate: camSnapshotFrameRate, EncodedPixels: true, HardwareEncoder: true,
		MinResolution: csdef.VideoResolutionStruct{Width: 1280, Height: 720}, MaxResolution: csdef.VideoResolutionStruct{Width: 1920, Height: 1080},
	}
	if id, err := (camSnapshotPort{c}).SnapshotStreamAllocate(ctx, encoded); err != nil || id != 2 {
		t.Fatalf("an encoded snapshot stream = %d, %v; want stream 2", id, err)
	}

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp:675-733 at 043d5633:
	// modify and deallocate find only an allocated stream.
	wantStatus(t, "SnapshotStreamModify", camSnapshotPort{c}.SnapshotStreamModify(ctx, 1, nil, nil), contract.StatusSuccess)
	wantStatus(t, "SnapshotStreamModify of stream 0", camSnapshotPort{c}.SnapshotStreamModify(ctx, 0, nil, nil), contract.StatusNotFound)
	wantStatus(t, "SnapshotStreamDeallocate", camSnapshotPort{c}.SnapshotStreamDeallocate(ctx, 1), contract.StatusSuccess)
	wantStatus(t, "a second SnapshotStreamDeallocate", camSnapshotPort{c}.SnapshotStreamDeallocate(ctx, 1), contract.StatusNotFound)
}

// TestCameraSimRestoresItsAllocations: a kept allocation the node's
// persister restores is the available stream's again (camera.go
// adoptAllocations).
func TestCameraSimRestoresItsAllocations(t *testing.T) {
	t.Parallel()
	off := false
	kept := csdef.Patch{
		AllocatedVideoStreams: &[]csdef.VideoStreamStruct{camVideo(2, cam60fps, camMaxVideoFrameRate, cam720Width, cam720Height, camMaxWidth, camMaxHeight)},
		AllocatedAudioStreams: &[]csdef.AudioStreamStruct{{AudioStreamId: 3, StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus, ChannelCount: 8, SampleRate: 48000, BitRate: 64000, BitDepth: 24}},
		AllocatedSnapshotStreams: &[]csdef.SnapshotStreamStruct{{
			SnapshotStreamId: 4, ImageCodec: csdef.ImageCodecJpeg, FrameRate: 30, MinResolution: csdef.VideoResolutionStruct{Width: 640, Height: 480},
			MaxResolution: csdef.VideoResolutionStruct{Width: 640, Height: 480}, Quality: 90,
			WatermarkEnabled: &off, OsdEnabled: &off, // "WMARK", "OSD"
		}},
	}
	c, _, _ := simCamera(t, cameraOptions{})
	simRestore(t, c.camera.CameraAvStreamManagement().Underlying(), kept)
	if !c.videos[1].allocated || c.videos[0].allocated || !c.audios[2].allocated || !c.snapshots[4] {
		t.Fatalf("restored allocations: videos %v %v, audio 3 %v, snapshot 4 %v", c.videos[0].allocated, c.videos[1].allocated, c.audios[2].allocated, c.snapshots[4])
	}
	// The next snapshot stream takes the id after the kept one.
	if id, err := (camSnapshotPort{c}).SnapshotStreamAllocate(context.Background(), csdef.SnapshotStreamStruct{
		ImageCodec: csdef.ImageCodecJpeg, FrameRate: 30, MinResolution: csdef.VideoResolutionStruct{Width: 1280, Height: 720}, MaxResolution: csdef.VideoResolutionStruct{Width: 1280, Height: 720},
	}); err != nil || id != 5 {
		t.Fatalf("a new snapshot stream = %d, %v; want 5", id, err)
	}
}

// TestCameraSimWebRTCProvider: the provider manager's sessions.
func TestCameraSimWebRTCProvider(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{deferredOffer: true})
	port := camProviderPort{c}
	ctx := context.Background()
	on := true
	args := func(id uint16) wpdef.OfferArgs {
		return wpdef.OfferArgs{
			SessionID: id, PeerNodeID: 0x55, OriginatingEndpointID: 2, StreamUsage: wpdef.StreamUsageLiveView, FabricIndex: 1,
			VideoStreams: &[]uint16{1, 2}, AudioStreams: &[]uint16{1}, MetadataEnabled: &on,
		}
	}

	// Mirrors chip examples/camera-app/linux/src/clusters/webrtc-provider/webrtc-provider-manager.cpp:238 at 043d5633:
	// DeferredOffer is the --camera-deferred-offer switch; the session
	// carries the request's peer and streams (:241-249, :276-286).
	s, deferred, err := port.SolicitOffer(ctx, args(1))
	if err != nil || !deferred {
		t.Fatalf("SolicitOffer = deferred %v, %v; want a deferred offer", deferred, err)
	}
	if s.Id != 1 || s.PeerNodeId != 0x55 || s.PeerEndpointId != 2 || s.FabricIndex != 1 || !s.MetadataEnabled ||
		s.VideoStreamId == nil || s.VideoStreamId.Value != 1 || s.AudioStreamId == nil || s.AudioStreamId.Value != 1 ||
		s.VideoStreams == nil || len(*s.VideoStreams) != 2 || s.AudioStreams == nil || len(*s.AudioStreams) != 1 {
		t.Fatalf("the solicited session = %+v", s)
	}
	bare, _, err := port.SolicitOffer(ctx, wpdef.OfferArgs{SessionID: 2, StreamUsage: wpdef.StreamUsageLiveView})
	if err != nil || bare.VideoStreamId == nil || !bare.VideoStreamId.Null || bare.VideoStreams != nil {
		t.Fatalf("a session without streams = %+v, %v; want null stream ids", bare, err)
	}
	if err := port.ProvideAnswer(ctx, 1, "v=0"); err != nil {
		t.Fatal(err)
	}
	if err := port.ProvideIceCandidates(ctx, 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := port.EndSession(ctx, 1, 2); err != nil {
		t.Fatal(err)
	}
}

// simEndOutOfResources is WebRTCEndReasonEnum OutOfResources, the
// generated value.
const simEndOutOfResources = uint8(wrdef.WebRTCEndReasonOutOfResources)

// simEnds is a PeerConnector that records the End commands the provider
// sends a requestor.
type simEnds struct {
	mu   sync.Mutex
	ends []wrdef.EndRequest
}

func (e *simEnds) ConnectPeer(context.Context, datatype.FabricIndex, datatype.NodeID) (camera.PeerSession, error) {
	return e, nil
}

func (e *simEnds) Invoke(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, command datatype.CommandID, fields spec.Encodable) (*spec.Node, error) {
	if req, ok := fields.(wrdef.EndRequest); ok && command == wrdef.CmdEnd {
		e.mu.Lock()
		e.ends = append(e.ends, req)
		e.mu.Unlock()
	}
	return nil, nil
}

func (e *simEnds) sent() []wrdef.EndRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.ends)
}

// TestCameraSimWebRTCSessionBound: the daemon declares the camera app's
// capacity as the provider's MaxSessions (issue #590) and the kit's
// server holds it, before the port is asked — a sixth ProvideOffer is
// RESOURCE_EXHAUSTED; a sixth SolicitOffer is answered with a session
// id and DeferredOffer false, the session is not entered, and the
// requestor is sent End with OutOfResources.
func TestCameraSimWebRTCSessionBound(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{deferredOffer: true})
	avsm := c.camera.CameraAvStreamManagement().Underlying()
	provider, ok := c.camera.WebRtcTransportProvider().Underlying().(*camera.Provider)
	if !ok {
		t.Fatalf("WebRtcTransportProvider is %T", c.camera.WebRtcTransportProvider().Underlying())
	}
	ends := &simEnds{}
	provider.AttachPeerConnector(ends)
	resp, status := simInvoke(avsm, csdef.CmdVideoStreamAllocate, simVideoRequest())
	if status != contract.StatusSuccess {
		t.Fatalf("VideoStreamAllocate: %v", status)
	}
	video := resp.(csdef.VideoStreamAllocateResponse).VideoStreamId
	usage, origin := wpdef.StreamUsageLiveView, datatype.EndpointNumber(2)
	offer := wpdef.ProvideOfferRequest{
		WebRtcSessionId: spec.NullOf[uint16](), Sdp: "v=0", StreamUsage: &usage, OriginatingEndpointId: &origin, VideoStreams: &[]uint16{video},
	}
	for i := range camMaxWebRTCSessions {
		if _, status := simInvoke(provider, wpdef.CmdProvideOffer, offer); status != contract.StatusSuccess {
			t.Fatalf("ProvideOffer %d: %v", i+1, status)
		}
	}
	if _, status := simInvoke(provider, wpdef.CmdProvideOffer, offer); status != contract.StatusResourceExhausted {
		t.Fatalf("a sixth ProvideOffer: %v, want RESOURCE_EXHAUSTED", status)
	}
	if n := len(provider.Sessions()); n != camMaxWebRTCSessions {
		t.Fatalf("sessions after the refused offer = %d, want %d", n, camMaxWebRTCSessions)
	}
	resp, status = simInvoke(provider, wpdef.CmdSolicitOffer, wpdef.SolicitOfferRequest{
		StreamUsage: usage, OriginatingEndpointId: origin, VideoStreams: &[]uint16{video},
	})
	if status != contract.StatusSuccess {
		t.Fatalf("a sixth SolicitOffer: %v, want a session id", status)
	}
	refused := resp.(wpdef.SolicitOfferResponse)
	if refused.DeferredOffer {
		t.Fatal("the refused SolicitOffer answered a deferred offer")
	}
	if n := len(provider.Sessions()); n != camMaxWebRTCSessions {
		t.Fatalf("sessions after the refused SolicitOffer = %d, want %d", n, camMaxWebRTCSessions)
	}
	waitFor(t, "the End of the refused session", func() bool { return len(ends.sent()) == 1 })
	if got := ends.sent()[0]; got.WebRtcSessionId != refused.WebRtcSessionId || got.Reason != simEndOutOfResources {
		t.Fatalf("End = %+v, want session %d with OutOfResources", got, refused.WebRtcSessionId)
	}
}

// TestCameraSimWebRTCReOffer: TC-WEBRTCP-2.30 against the provider server
// and the daemon's port — a re-offer that names no deprecated stream id
// keeps the session's streams and answers its id.
func TestCameraSimWebRTCReOffer(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	avsm := c.camera.CameraAvStreamManagement().Underlying()
	provider := c.camera.WebRtcTransportProvider().Underlying()

	// TC_WEBRTCP_2_30.py:117-122 at 043d5633: one audio and one video
	// stream.
	resp, status := simInvoke(avsm, csdef.CmdVideoStreamAllocate, simVideoRequest())
	if status != contract.StatusSuccess {
		t.Fatalf("VideoStreamAllocate: %v", status)
	}
	video := resp.(csdef.VideoStreamAllocateResponse).VideoStreamId
	mono := csdef.AudioStreamAllocateRequest{StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus, ChannelCount: 1, SampleRate: 48000, BitRate: 20000, BitDepth: 24}
	resp, status = simInvoke(avsm, csdef.CmdAudioStreamAllocate, mono)
	if status != contract.StatusSuccess {
		t.Fatalf("AudioStreamAllocate: %v", status)
	}
	audio := resp.(csdef.AudioStreamAllocateResponse).AudioStreamId

	usage := wpdef.StreamUsageLiveView
	origin := datatype.EndpointNumber(2)
	offer := func(id spec.Nullable[uint16]) wpdef.ProvideOfferRequest {
		return wpdef.ProvideOfferRequest{
			WebRtcSessionId: id, Sdp: "v=0", StreamUsage: &usage, OriginatingEndpointId: &origin,
			VideoStreams: &[]uint16{video}, AudioStreams: &[]uint16{audio},
		}
	}

	// TC_WEBRTCP_2_30.py:141-155 at 043d5633 (step 4): a new session.
	resp, status = simInvoke(provider, wpdef.CmdProvideOffer, offer(spec.NullOf[uint16]()))
	if status != contract.StatusSuccess {
		t.Fatalf("ProvideOffer with a null session id: %v", status)
	}
	saved := resp.(wpdef.ProvideOfferResponse).WebRtcSessionId

	// TC_WEBRTCP_2_30.py:183-197 at 043d5633 (step 7): the re-offer of the
	// saved id, its streams as VideoStreams and AudioStreams, answers
	// ProvideOfferResponse with the same id.
	resp, status = simInvoke(provider, wpdef.CmdProvideOffer, offer(spec.Nullable[uint16]{Value: saved}))
	if status != contract.StatusSuccess {
		t.Fatalf("the re-offer of session %d: %v, want ProvideOfferResponse", saved, status)
	}
	if got := resp.(wpdef.ProvideOfferResponse).WebRtcSessionId; got != saved {
		t.Fatalf("the re-offer answered session %d, want %d", got, saved)
	}
	// The session holds the re-offer's streams, the first of each kind as
	// the deprecated single id (videoStreamID, audioStreamID,
	// webrtc-provider-manager.cpp:478-557 at 043d5633), and counts each once.
	sessions := c.camera.WebRtcTransportProvider().Underlying().(*camera.Provider).Sessions()
	if len(sessions) != 1 || sessions[0].VideoStreams == nil || !slices.Equal(*sessions[0].VideoStreams, []uint16{video}) ||
		sessions[0].AudioStreams == nil || !slices.Equal(*sessions[0].AudioStreams, []uint16{audio}) {
		t.Fatalf("CurrentSessions after the re-offer = %+v, want the session with its streams", sessions)
	}
	if s := sessions[0]; s.VideoStreamId == nil || s.VideoStreamId.Null || s.VideoStreamId.Value != video ||
		s.AudioStreamId == nil || s.AudioStreamId.Null || s.AudioStreamId.Value != audio {
		t.Fatalf("the re-offered session's single ids = %v, %v; want %d, %d", s.VideoStreamId, s.AudioStreamId, video, audio)
	}
	if v, a := simRefCounts(t, c); v != 1 || a != 1 {
		t.Fatalf("reference counts after the re-offer %d/%d, want 1/1", v, a)
	}
	// A null video id takes the video out of the session.
	audioOnly := offer(spec.Nullable[uint16]{Value: saved})
	null := spec.NullOf[uint16]()
	audioOnly.VideoStreams, audioOnly.AudioStreams, audioOnly.VideoStreamId = nil, nil, &null
	if _, status := simInvoke(provider, wpdef.CmdProvideOffer, audioOnly); status != contract.StatusSuccess {
		t.Fatalf("the re-offer without video: %v", status)
	}
	if v, a := simRefCounts(t, c); v != 0 || a != 1 {
		t.Fatalf("reference counts after the re-offer without video %d/%d, want 0/1", v, a)
	}
}

// waitFor waits for cond, which goroutines the step started make true.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for !cond() {
		if ctx.Err() != nil {
			t.Fatalf("%s: timed out", what)
		}
		runtime.Gosched()
	}
}

// simRestore gives srv the values a store kept, as the node's persister
// does before it serves the camera.
func simRestore(t *testing.T, srv contract.ClusterServer, kept specserver.Patch) {
	t.Helper()
	if err := srv.(specserver.Restorer).RestoreAttributes(t.Context(), kept); err != nil {
		t.Fatal(err)
	}
}

// simRestorePush restores conns as the push transports the camera kept.
func simRestorePush(t *testing.T, c *demoCamera, conns []padef.TransportConfigurationStruct) {
	t.Helper()
	simRestore(t, c.camera.PushAvStreamTransport().Underlying(), padef.Patch{CurrentConnections: &conns})
}

// simConnections are three kept push transports of fabric 1: 1 continuous,
// 2 motion-triggered, 3 command-triggered, all CMAF and Inactive.
func simConnections() []padef.TransportConfigurationStruct {
	return simConnectionsWith(padef.TransportMotionTriggerTimeControlStruct{InitialDuration: 4, AugmentationDuration: 4, MaxDuration: 7, BlindDuration: 3})
}

// simConnectionsWith is simConnections with the motion transport's time
// control tc.
func simConnectionsWith(tc padef.TransportMotionTriggerTimeControlStruct) []padef.TransportConfigurationStruct {
	noPreRoll := uint16(0) // MaxPreRollLen is "TriggerType == Command | TriggerType == Motion"
	conn := func(id uint16, trigger padef.TransportTriggerOptionsStruct) padef.TransportConfigurationStruct {
		return padef.TransportConfigurationStruct{
			ConnectionId: id, TransportStatus: padef.TransportStatusInactive, FabricIndex: 1,
			TransportOptions: &padef.TransportOptionsStruct{
				StreamUsage: padef.StreamUsageRecording, TlsEndpointId: 1, Url: "https://camera.example/push/",
				TriggerOptions: trigger, IngestMethod: padef.IngestMethodsCmafIngest,
				// CMAF options are "ContainerType == CMAF".
				ContainerOptions: padef.ContainerOptionsStruct{ContainerType: padef.ContainerFormatCmaf, CmafContainerOptions: &padef.CMAFContainerOptionsStruct{SegmentDuration: 4000, ChunkDuration: 1000}},
			},
		}
	}
	motion := padef.TransportTriggerOptionsStruct{
		TriggerType:       padef.TransportTriggerTypeMotion,
		MotionTimeControl: &tc,
		MaxPreRollLen:     &noPreRoll,
	}
	return []padef.TransportConfigurationStruct{
		conn(1, padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeContinuous}),
		conn(2, motion),
		conn(3, padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeCommand, MaxPreRollLen: &noPreRoll}),
	}
}

// wantPush asserts the next event is the push transport's begin (with its
// CMAF session) or end of connection id.
func wantPush(t *testing.T, rec *simEvents, event datatype.EventID, id uint16, session uint64) simEvent {
	t.Helper()
	e := rec.next(t)
	if e.cluster != padef.ClusterID || e.event != event {
		t.Fatalf("event 0x%02X of cluster 0x%04X, want 0x%02X of PushAvStreamTransport", e.event, e.cluster, event)
	}
	var gotID uint16
	var number *uint64
	switch d := e.data.(type) {
	case padef.PushTransportBeginEvent:
		gotID, number = d.ConnectionId, d.CmafSessionNumber
	case padef.PushTransportEndEvent:
		gotID, number = d.ConnectionId, d.CmafSessionNumber
	}
	if gotID != id || number == nil || *number != session {
		t.Fatalf("event %+v, want connection %d in CMAF session %d", e.data, id, session)
	}
	return e
}

// TestCameraSimPushTransportLifecycle: a continuous transport records while
// Active, a command-triggered one for its InitialDuration, and no Active
// while a privacy mode is on.
func TestCameraSimPushTransportLifecycle(t *testing.T) {
	t.Parallel()
	c, fake, rec := simCamera(t, cameraOptions{})
	simRestorePush(t, c, simConnections())
	port := camPushPort{c}
	ctx := context.Background()

	// Mirrors chip examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp:896-903 at 043d5633:
	// a continuous transport set Active starts recording at once
	// (:563-605: PushTransportBegin), each begin a new CMAF session.
	if err := port.SetTransportStatus(ctx, []uint16{1, 9}, padef.TransportStatusActive); err != nil {
		t.Fatal(err)
	}
	if b := wantPush(t, rec, padef.EventPushTransportBegin, 1, 1).data.(padef.PushTransportBeginEvent); b.TriggerType != padef.TransportTriggerTypeContinuous || b.ActivationReason != nil {
		t.Fatalf("the continuous begin = %+v", b)
	}
	if err := port.SetTransportStatus(ctx, []uint16{1}, padef.TransportStatusActive); err != nil {
		t.Fatal(err)
	}
	rec.none(t)
	if err := port.SetTransportStatus(ctx, []uint16{1}, padef.TransportStatusInactive); err != nil {
		t.Fatal(err)
	}
	wantPush(t, rec, padef.EventPushTransportEnd, 1, 1)
	if err := port.SetTransportStatus(ctx, []uint16{1}, padef.TransportStatusActive); err != nil {
		t.Fatal(err)
	}
	wantPush(t, rec, padef.EventPushTransportBegin, 1, 2)
	if n, ok := port.CMAFSessionNumber(ctx, 1); !ok || n != 2 {
		t.Fatalf("CMAFSessionNumber(1) = %d, %v; want 2", n, ok)
	}
	if _, ok := port.CMAFSessionNumber(ctx, 9); ok {
		t.Fatal("an unknown connection has a CMAF session")
	}

	// Mirrors chip examples/camera-app/linux/src/clusters/push-av-stream-transport/push-av-stream-manager.cpp:433-450 at 043d5633:
	// no Active while a privacy mode is on (INVALID_IN_STATE).
	f := &fleet{camera: c}
	if err := f.applyCameraPipeCommand(ctx, `{"Name":"SetHardPrivacyModeOn","Value":true}`); err != nil {
		t.Fatal(err)
	}
	if !c.camera.CameraAvStreamManagement().Get(ctx).HardPrivacyModeOn {
		t.Fatal("HardPrivacyModeOn is off after the app-pipe command")
	}
	// The recording ends with the mode on and starts a new session with it
	// off (camera_privacy_test.go has the modes and usages).
	wantPush(t, rec, padef.EventPushTransportEnd, 1, 2)
	wantStatus(t, "Active under hard privacy", port.SetTransportStatus(ctx, []uint16{3}, padef.TransportStatusActive), contract.StatusInvalidInState)
	if err := f.applyCameraPipeCommand(ctx, `{"Name":"SetHardPrivacyModeOn","Value":false}`); err != nil {
		t.Fatal(err)
	}
	wantPush(t, rec, padef.EventPushTransportBegin, 1, 3)

	// A command-triggered transport records only on ManuallyTriggerTransport
	// while Active, for its InitialDuration; the camera-app's manager hands
	// the time control and the trigger to the transport
	// (push-av-stream-manager.cpp:482-508 at 043d5633).
	userInitiated := padef.TriggerActivationReasonUserInitiated
	if err := port.ManuallyTriggerTransport(ctx, 3, userInitiated, nil); err != nil {
		t.Fatal(err)
	}
	rec.none(t)
	if err := port.SetTransportStatus(ctx, []uint16{3}, padef.TransportStatusActive); err != nil {
		t.Fatal(err)
	}
	rec.none(t)
	if err := port.ManuallyTriggerTransport(ctx, 3, userInitiated, &padef.TransportMotionTriggerTimeControlStruct{InitialDuration: 5, MaxDuration: 8}); err != nil {
		t.Fatal(err)
	}
	if b := wantPush(t, rec, padef.EventPushTransportBegin, 3, 1).data.(padef.PushTransportBeginEvent); b.ActivationReason == nil || *b.ActivationReason != userInitiated {
		t.Fatalf("the manual begin = %+v, want reason UserInitiated", b)
	}
	fake.Advance(4 * time.Second)
	rec.none(t)
	fake.Advance(time.Second)
	wantPush(t, rec, padef.EventPushTransportEnd, 3, 1)
	wantStatus(t, "ManuallyTriggerTransport of an unknown connection", port.ManuallyTriggerTransport(ctx, 9, userInitiated, nil), contract.StatusNotFound)

	// The rest of the port: nothing uploads, nothing is limited.
	if port.TransportBusy(ctx, 1) {
		t.Fatal("a transport is busy")
	}
	if err := port.ValidateBandwidthLimit(ctx, padef.StreamUsageRecording, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := port.AllocatePushTransport(ctx, 4, 1, padef.TransportOptionsStruct{TriggerOptions: padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeCommand}}, padef.TLSCredentials{}); err != nil {
		t.Fatal(err)
	}
	if err := port.ModifyPushTransport(ctx, 4, padef.TransportOptionsStruct{TriggerOptions: padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeContinuous}}, padef.TLSCredentials{}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	got := c.transports[4].trigger.TriggerType
	c.mu.Unlock()
	if got != padef.TransportTriggerTypeContinuous {
		t.Fatalf("the modified trigger = %v", got)
	}
	if err := port.DeallocatePushTransport(ctx, 4); err != nil {
		t.Fatal(err)
	}
	if err := port.DeallocatePushTransport(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, ok := port.CMAFSessionNumber(ctx, 4); ok {
		t.Fatal("a deallocated transport keeps its CMAF session")
	}
}

// TestCameraSimMotionTransport: a ZoneTriggered motion starts the Active
// motion transports' recording for the InitialDuration, augmented up to the
// MaxDuration, then a blind period.
func TestCameraSimMotionTransport(t *testing.T) {
	t.Parallel()
	c, fake, rec := simCamera(t, cameraOptions{})
	simRestorePush(t, c, simConnections())
	port := camPushPort{c}
	ctx := context.Background()
	f := &fleet{camera: c}

	// Mirrors chip examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp:904-932 at 043d5633:
	// a motion before the transport went Active starts its recording for
	// the rest of the detected duration.
	c.motionTriggered(ctx)
	rec.none(t)
	fake.Advance(time.Second)
	if err := port.SetTransportStatus(ctx, []uint16{2}, padef.TransportStatusActive); err != nil {
		t.Fatal(err)
	}
	if b := wantPush(t, rec, padef.EventPushTransportBegin, 2, 1).data.(padef.PushTransportBeginEvent); b.ActivationReason != nil {
		t.Fatalf("the motion begin = %+v, want no reason: it is a Command trigger's", b)
	}
	fake.Advance(2 * time.Second)
	rec.none(t)
	fake.Advance(time.Second)
	wantPush(t, rec, padef.EventPushTransportEnd, 2, 1)

	// Mirrors chip examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp:403-456 at 043d5633:
	// a motion in the blind period after the recording is ignored.
	fake.Advance(time.Second / 2)
	if err := f.applyCameraPipeCommand(ctx, `{"Name":"ZoneTriggered","ZoneId":[]}`); err != nil {
		t.Fatal(err)
	}
	rec.none(t)

	// Mirrors chip examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp:458-508 at 043d5633:
	// after the blind period a motion starts a new recording, a second
	// one within it augments the recording, bounded by the maximum clip
	// duration (4 s + 4 s, at most 7 s).
	fake.Advance(3 * time.Second)
	c.motionTriggered(ctx)
	wantPush(t, rec, padef.EventPushTransportBegin, 2, 2)
	fake.Advance(time.Second)
	c.motionTriggered(ctx)
	fake.Advance(5 * time.Second)
	rec.none(t)
	fake.Advance(time.Second)
	wantPush(t, rec, padef.EventPushTransportEnd, 2, 2)

	// Set Inactive with an expired motion: nothing records once it is
	// Active again (pushav-transport.cpp:916-920).
	if err := port.SetTransportStatus(ctx, []uint16{2}, padef.TransportStatusInactive); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Minute)
	if err := port.SetTransportStatus(ctx, []uint16{2}, padef.TransportStatusActive); err != nil {
		t.Fatal(err)
	}
	rec.none(t)
}

// TestCameraSimMotionTransportAugmentation: chip's PushAVTransport augments
// a recording once, then again only once the clip ran for the previous
// detected duration, and its blind period starts at the instant the
// recording ends, to the exact time (chip's arithmetic).
func TestCameraSimMotionTransportAugmentation(t *testing.T) {
	t.Parallel()
	tc := padef.TransportMotionTriggerTimeControlStruct{InitialDuration: 4, AugmentationDuration: 2, MaxDuration: 20, BlindDuration: 3}
	c, fake, rec := simCamera(t, cameraOptions{})
	simRestorePush(t, c, simConnectionsWith(tc))
	port := camPushPort{c}
	if err := port.SetTransportStatus(context.Background(), []uint16{2}, padef.TransportStatusActive); err != nil {
		t.Fatal(err)
	}
	rec.none(t)
	// endsAfter asserts the recording of session ends exactly d from now.
	endsAfter := func(d time.Duration, session uint64) {
		t.Helper()
		fake.Advance(d - time.Millisecond)
		rec.none(t)
		fake.Advance(time.Millisecond)
		wantPush(t, rec, padef.EventPushTransportEnd, 2, session)
	}

	// Mirrors chip examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp:490-505 at 043d5633:
	// motions at 0 s, 1 s and 2 s — the second augments (not augmented
	// yet), the third does not (2 s < the previous 4 s): the
	// recording ends at 4 s + 2 s.
	c.motionTriggered(t.Context())
	wantPush(t, rec, padef.EventPushTransportBegin, 2, 1)
	fake.Advance(time.Second)
	c.motionTriggered(t.Context())
	fake.Advance(time.Second)
	c.motionTriggered(t.Context())
	endsAfter(4*time.Second, 1)

	// Mirrors chip examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp:403-419 at 043d5633:
	// a motion at the recording's end instant is inside the blind period
	// and begins nothing.
	c.motionTriggered(t.Context())
	rec.none(t)
	// The period ends BlindDuration later, exclusive: a motion then begins
	// a new recording.
	fake.Advance(3 * time.Second)
	c.motionTriggered(t.Context())
	wantPush(t, rec, padef.EventPushTransportBegin, 2, 2)

	// Mirrors chip examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp:490 at 043d5633:
	// motions at 0 s, 1 s and 4 s — the third comes at the previous
	// detected duration (>=) and augments again: 4 s + 2 s + 2 s.
	fake.Advance(time.Second)
	c.motionTriggered(t.Context())
	fake.Advance(3 * time.Second)
	c.motionTriggered(t.Context())
	endsAfter(4*time.Second, 2)

	// Mirrors chip examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp:412-418 at 043d5633:
	// no motion is blind before the period starts, not even 500 ms: the
	// recording gets its first augmentation and ends after
	// InitialDuration + AugmentationDuration, 4 s + 2 s.
	fake.Advance(3 * time.Second)
	c.motionTriggered(t.Context())
	wantPush(t, rec, padef.EventPushTransportBegin, 2, 3)
	fake.Advance(4*time.Second - 500*time.Millisecond)
	c.motionTriggered(t.Context())
	rec.none(t)
	endsAfter(time.Duration(tc.InitialDuration+tc.AugmentationDuration)*time.Second-3500*time.Millisecond, 3)
}

// TestCameraSimMechanicalPTZ: a mechanical move completes two seconds
// after it starts.
func TestCameraSimMechanicalPTZ(t *testing.T) {
	t.Parallel()
	c, fake, _ := simCamera(t, cameraOptions{})
	avsum := c.camera.CameraAvSettingsUserLevelManagement()
	ctx := context.Background()
	pan, tilt, zoom := int16(10), int16(-20), uint8(5)

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avsettingsuserlevel-mgmt/camera-avsettingsuserlevel-manager.cpp:71-77 at 043d5633:
	// the move starts, a two-second timer mimics the movement, and its
	// expiry completes it (onTimerExpiry, :336-344).
	if _, status := simInvoke(avsum.Underlying(), avdef.CmdMptzSetPosition, avdef.MptzSetPositionRequest{Pan: &pan, Tilt: &tilt, Zoom: &zoom}); status != contract.StatusSuccess {
		t.Fatalf("MPTZSetPosition: %v", status)
	}
	if got := avsum.Get(ctx).MovementState; got != avdef.PhysicalMovementMoving {
		t.Fatalf("MovementState after MPTZSetPosition = %v, want Moving", got)
	}
	fake.Advance(camMoveDuration - time.Millisecond)
	if got := avsum.Get(ctx).MovementState; got != avdef.PhysicalMovementMoving {
		t.Fatalf("MovementState before two seconds = %v, want Moving", got)
	}
	fake.Advance(time.Millisecond)
	st := avsum.Get(ctx)
	if st.MovementState != avdef.PhysicalMovementIdle || st.MptzPosition.Pan == nil || *st.MptzPosition.Pan != pan ||
		*st.MptzPosition.Tilt != tilt || *st.MptzPosition.Zoom != zoom {
		t.Fatalf("after two seconds: MovementState %v, MPTZPosition %+v", st.MovementState, st.MptzPosition)
	}

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avsettingsuserlevel-mgmt/camera-avsettingsuserlevel-manager.cpp:80-130 at 043d5633:
	// the relative move and the move to a preset run the same timer; a
	// preset save and removal take effect at once.
	ptz := camPTZ{c}
	if err := ptz.MptzRelativeMove(ctx, avdef.MPTZStruct{Pan: &pan}); err != nil {
		t.Fatal(err)
	}
	if err := ptz.MptzMoveToPreset(ctx, 1, avdef.MPTZStruct{Pan: &pan}); err != nil {
		t.Fatal(err)
	}
	if n := fake.Pending(); n != 2 {
		t.Fatalf("%d movement timers pending, want 2", n)
	}
	fake.Advance(camMoveDuration)
	if err := ptz.MptzSavePreset(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := ptz.MptzRemovePreset(ctx, 1); err != nil {
		t.Fatal(err)
	}
}

// TestCameraSimDigitalPTZ: the viewport of an allocated stream.
func TestCameraSimDigitalPTZ(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	ctx := context.Background()
	if _, status := simInvoke(c.camera.CameraAvStreamManagement().Underlying(), csdef.CmdVideoStreamAllocate, simVideoRequest()); status != contract.StatusSuccess {
		t.Fatalf("VideoStreamAllocate: %v", status)
	}
	ptz := camPTZ{c}

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avsettingsuserlevel-mgmt/camera-avsettingsuserlevel-manager.cpp:167-214 at 043d5633:
	// inside the stream's viewport limits (:180-190), at the stream's
	// aspect ratio to two places (:194-206); an unallocated stream is
	// NOT_FOUND.
	wantStatus(t, "a 630x354 viewport under the limits", ptz.DptzSetViewport(ctx, 1, avdef.ViewportStruct{X2: 630, Y2: 354}), contract.StatusConstraintError)
	wantStatus(t, "a 100x100 viewport", ptz.DptzSetViewport(ctx, 1, avdef.ViewportStruct{X2: 100, Y2: 100}), contract.StatusConstraintError)
	wantStatus(t, "a 2000x1200 viewport", ptz.DptzSetViewport(ctx, 1, avdef.ViewportStruct{X2: 2000, Y2: 1200}), contract.StatusConstraintError)
	wantStatus(t, "a 4:3 viewport on a 16:9 stream", ptz.DptzSetViewport(ctx, 1, avdef.ViewportStruct{X2: 640, Y2: 480}), contract.StatusConstraintError)
	wantStatus(t, "the viewport of stream 2", ptz.DptzSetViewport(ctx, 2, avdef.ViewportStruct{X2: 1280, Y2: 720}), contract.StatusNotFound)
	if _, status := simInvoke(c.camera.CameraAvSettingsUserLevelManagement().Underlying(), avdef.CmdDptzSetViewport,
		avdef.DptzSetViewportRequest{VideoStreamId: 1, Viewport: avdef.ViewportStruct{X2: 1280, Y2: 720}}); status != contract.StatusSuccess {
		t.Fatalf("DPTZSetViewport 1280x720: %v", status)
	}

	// Mirrors chip examples/camera-app/linux/src/clusters/camera-avsettingsuserlevel-mgmt/camera-avsettingsuserlevel-manager.cpp:216-311 at 043d5633:
	// a stream not allocated is NOT_FOUND (:309-310).
	i16 := func(v int16) *int16 { return &v }
	_, err := ptz.DptzRelativeMove(ctx, avdef.DptzRelativeMoveRequest{VideoStreamId: 2, DeltaX: i16(1)})
	wantStatus(t, "a relative move of stream 2", err, contract.StatusNotFound)
}

// TestCameraSimViewportLimits: the camera-app's GetViewportLimits
// (camera-avsettingsuserlevel-manager.cpp:144-163 at 043d5633) for a 1080p
// and a 720p stream.
func TestCameraSimViewportLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stream                 csdef.VideoResolutionStruct
		minW, minH, maxW, maxH int
	}{
		{csdef.VideoResolutionStruct{Width: 1920, Height: 1080}, 640, 360, 1920, 1080},
		{csdef.VideoResolutionStruct{Width: 1280, Height: 720}, 640, 360, 1920, 1080},
	} {
		minW, minH, maxW, maxH := camViewportLimits(tc.stream)
		if minW != tc.minW || minH != tc.minH || maxW != tc.maxW || maxH != tc.maxH {
			t.Errorf("limits of %dx%d = %dx%d..%dx%d, want %dx%d..%dx%d", tc.stream.Width, tc.stream.Height,
				minW, minH, maxW, maxH, tc.minW, tc.minH, tc.maxW, tc.maxH)
		}
	}
}

// TestCameraSimAVSUM28 runs the sequence of chip
// src/python_testing/TC_AVSUM_2_8.py at 043d5633 through the server
// against the camera-app's DPTZRelativeMove, with its assertions, and
// pins the viewports AVSUM/2.8 has for a stream of 1080p and one of
// 720p.
func TestCameraSimAVSUM28(t *testing.T) {
	t.Parallel()
	vp := func(x1, y1, x2, y2 uint16) avdef.ViewportStruct {
		return avdef.ViewportStruct{X1: x1, Y1: y1, X2: x2, Y2: y2}
	}
	for _, tc := range []struct {
		name                        string
		maxRes                      csdef.VideoResolutionStruct
		id                          uint16
		step5, step7, step9, step15 avdef.ViewportStruct
		step16, step18, step21      avdef.ViewportStruct
	}{
		{
			"1080p stream",
			csdef.VideoResolutionStruct{Width: 1920, Height: 1080},
			3,
			vp(960, 0, 1920, 540), vp(0, 0, 960, 540), vp(960, 540, 1920, 1080), vp(100, 100, 1060, 640),
			vp(1120, 630, 1760, 990), vp(0, 0, 1920, 1080), vp(0, 0, 1920, 1080),
		},
		{
			"720p stream",
			csdef.VideoResolutionStruct{Width: 1280, Height: 720},
			1,
			vp(1280, 0, 1920, 360), vp(0, 0, 640, 360), vp(1280, 720, 1920, 1080), vp(100, 100, 740, 460),
			vp(1280, 720, 1920, 1080), vp(0, 0, 1920, 1080), vp(0, 0, 1920, 1080),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, _, _ := simCamera(t, cameraOptions{})
			ctx := context.Background()
			avsum := c.camera.CameraAvSettingsUserLevelManagement()
			sw, sh := int(camMaxWidth), int(camMaxHeight)
			i16 := func(v int) *int16 { n := int16(v); return &n } //nolint:gosec // the case's deltas fit
			i8 := func(v int8) *int8 { return &v }
			move := func(step string, req avdef.DptzRelativeMoveRequest, want contract.Status) {
				t.Helper()
				if _, status := simInvoke(avsum.Underlying(), avdef.CmdDptzRelativeMove, req); status != want {
					t.Fatalf("step %s: DPTZRelativeMove %+v: %v, want %v", step, req, status, want)
				}
			}
			viewport := func() avdef.ViewportStruct {
				for _, s := range avsum.Get(ctx).DptzStreams {
					if s.VideoStreamId == tc.id {
						return s.Viewport
					}
				}
				t.Fatalf("stream %d not in DPTZStreams", tc.id)
				return avdef.ViewportStruct{}
			}
			at := func(step string, want avdef.ViewportStruct) {
				t.Helper()
				if got := viewport(); got != want {
					t.Fatalf("step %s: viewport %+v, want %+v", step, got, want)
				}
			}

			// Step 2 (TC_AVSUM_2_8.py:99-103): an unknown stream.
			move("2", avdef.DptzRelativeMoveRequest{VideoStreamId: 5, ZoomDelta: i8(50)}, contract.StatusNotFound)
			// Step 3 (TC_AVSUM_2_8.py:107): allocate.
			req := simVideoRequest()
			req.MaxResolution = tc.maxRes
			resp, status := simInvoke(c.camera.CameraAvStreamManagement().Underlying(), csdef.CmdVideoStreamAllocate, req)
			if status != contract.StatusSuccess {
				t.Fatalf("VideoStreamAllocate: %v", status)
			}
			if id := resp.(csdef.VideoStreamAllocateResponse).VideoStreamId; id != tc.id {
				t.Fatalf("allocated stream %d, want %d", id, tc.id)
			}
			// Step 4 (TC_AVSUM_2_8.py:111): a zoom delta out of range.
			move("4", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, ZoomDelta: i8(101)}, contract.StatusConstraintError)

			// Step 5 (TC_AVSUM_2_8.py:117-137): the viewport at the top right, half the
			// stream's width, no smaller than the minimum viewport.
			st, mw, mh := tc.maxRes, int(camMinWidth), int(camMinHeight)
			w := max(int(st.Width)/2, mw)
			h := int(math.Round(float64(w) * float64(st.Height) / float64(st.Width)))
			if h < mh {
				h = mh
				w = int(math.Round(float64(h) * float64(st.Width) / float64(st.Height)))
			}
			start := vp(uint16(sw-w), 0, uint16(sw), uint16(h)) //nolint:gosec // inside the sensor
			if _, status := simInvoke(avsum.Underlying(), avdef.CmdDptzSetViewport,
				avdef.DptzSetViewportRequest{VideoStreamId: tc.id, Viewport: start}); status != contract.StatusSuccess {
				t.Fatalf("step 5: DPTZSetViewport %+v: %v", start, status)
			}
			at("5", tc.step5)

			// Steps 6-10 (TC_AVSUM_2_8.py:141-170): a move past an edge pins the
			// viewport there with its size kept.
			move("6", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, DeltaX: i16(-2 * (sw - w)), DeltaY: i16(-2 * h)}, contract.StatusSuccess)
			at("7", vp(0, 0, uint16(w), uint16(h))) //nolint:gosec // inside the sensor
			at("7", tc.step7)
			move("8", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, DeltaX: i16(sw), DeltaY: i16(sh)}, contract.StatusSuccess)
			at("9", vp(uint16(sw-w), uint16(sh-h), uint16(sw), uint16(sh))) //nolint:gosec // inside the sensor
			at("9", tc.step9)
			move("10", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, DeltaX: i16(-sw), DeltaY: i16(-sh)}, contract.StatusSuccess)
			at("10", vp(0, 0, uint16(w), uint16(h))) //nolint:gosec // inside the sensor

			// Steps 11-15 (TC_AVSUM_2_8.py:173-195): a move inside the sensor shifts it.
			prev := viewport()
			dx := min(100, sw-int(prev.X2))
			move("11", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, DeltaX: i16(dx)}, contract.StatusSuccess)
			at("13", vp(prev.X1+uint16(dx), prev.Y1, prev.X2+uint16(dx), prev.Y2)) //nolint:gosec // dx ≤ 100
			prev = viewport()
			dy := min(100, sh-int(prev.Y2))
			move("14", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, DeltaY: i16(dy)}, contract.StatusSuccess)
			at("15", vp(prev.X1, prev.Y1+uint16(dy), prev.X2, prev.Y2+uint16(dy))) //nolint:gosec // dy ≤ 100
			at("15", tc.step15)

			// Steps 16-17 (TC_AVSUM_2_8.py:201-222): to the bottom right, then a full
			// zoom in, inside the sensor and no smaller than the minimum
			// viewport; a second one changes nothing.
			prev = viewport()
			move("16", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, DeltaX: i16(sw - int(prev.X2)), DeltaY: i16(sh - int(prev.Y2))}, contract.StatusSuccess)
			move("16", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, ZoomDelta: i8(100)}, contract.StatusSuccess)
			in := viewport()
			if int(in.X2-in.X1) < mw || int(in.Y2-in.Y1) < mh || int(in.X2) > sw || int(in.Y2) > sh {
				t.Fatalf("step 16: viewport %+v", in)
			}
			at("16", tc.step16)
			move("17", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, ZoomDelta: i8(100)}, contract.StatusSuccess)
			at("17", in)

			// Step 18 (TC_AVSUM_2_8.py:227-242): full zooms out, at most 20, until the
			// viewport stops changing, then the sensor's width or height.
			out, stable := viewport(), false
			for range 20 {
				move("18", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, ZoomDelta: i8(-100)}, contract.StatusSuccess)
				next := viewport()
				if next == out {
					stable = true
					break
				}
				out = next
			}
			if !stable || (int(out.X2-out.X1) != sw && int(out.Y2-out.Y1) != sh) || int(out.X2) > sw || int(out.Y2) > sh {
				t.Fatalf("step 18: viewport %+v, stable %v", out, stable)
			}
			at("18", tc.step18)

			// Steps 19-21 (TC_AVSUM_2_8.py:249-264): a tenth of the sensor, the origin
			// clamped to the sensor, the size kept.
			dx, dy = sw/10, sh/10
			move("19", avdef.DptzRelativeMoveRequest{VideoStreamId: tc.id, DeltaX: i16(dx), DeltaY: i16(dy)}, contract.StatusSuccess)
			ow, oh := int(out.X2-out.X1), int(out.Y2-out.Y1)
			x1, y1 := min(int(out.X1)+dx, sw-ow), min(int(out.Y1)+dy, sh-oh)
			at("21", vp(uint16(x1), uint16(y1), uint16(x1+ow), uint16(y1+oh))) //nolint:gosec // inside the sensor
			at("21", tc.step21)
		})
	}
}

// simZone creates a triangle zone through the server.
func simZone(t *testing.T, c *demoCamera, offset uint16) uint16 {
	t.Helper()
	zone := zmdef.TwoDCartesianZoneStruct{Name: "zone", Use: zmdef.ZoneUseMotion, Vertices: []zmdef.TwoDCartesianVertexStruct{
		{X: 10 + offset, Y: 20 + offset}, {X: 30 + offset, Y: 20 + offset}, {X: 20 + offset, Y: 40 + offset},
	}}
	resp, status := simInvoke(c.camera.ZoneManagement().Underlying(), zmdef.CmdCreateTwoDCartesianZone, zmdef.CreateTwoDCartesianZoneRequest{Zone: zone})
	if status != contract.StatusSuccess {
		t.Fatalf("CreateTwoDCartesianZone: %v", status)
	}
	return resp.(zmdef.CreateTwoDCartesianZoneResponse).ZoneId
}

// wantZone asserts the next event is the zone management's event for
// zone with reason.
func wantZone(t *testing.T, rec *simEvents, event datatype.EventID, zone uint16, reason uint8) {
	t.Helper()
	e := rec.next(t)
	if e.cluster != zmdef.ClusterID || e.event != event {
		t.Fatalf("event 0x%02X of cluster 0x%04X, want 0x%02X of ZoneManagement", e.event, e.cluster, event)
	}
	switch d := e.data.(type) {
	case zmdef.ZoneTriggeredEvent:
		if d.Zone == zone && uint8(d.Reason) == reason {
			return
		}
	case zmdef.ZoneStoppedEvent:
		if d.Zone == zone && uint8(d.Reason) == reason {
			return
		}
	}
	t.Fatalf("event %+v, want zone %d with reason %d", e.data, zone, reason)
}

// TestCameraSimZoneTriggers: the zone IDs the port keeps and the zone
// manager's trigger timing through the app pipe's ZoneTriggered.
func TestCameraSimZoneTriggers(t *testing.T) {
	t.Parallel()
	c, fake, rec := simCamera(t, cameraOptions{})
	zones := c.camera.ZoneManagement().Underlying()
	f := &fleet{camera: c}
	ctx := context.Background()

	// The server assigns the zone IDs (camera.Zones), from 0 and without
	// reusing a removed zone's (matter.js ZoneManagementServer.ts:243-250
	// at 2fc8945be); the port keeps them.
	zero, one := simZone(t, c, 0), simZone(t, c, 100)
	if zero != 0 || one != 1 {
		t.Fatalf("the first zones = %d, %d; want 0, 1", zero, one)
	}
	if _, status := simInvoke(zones, zmdef.CmdRemoveZone, zmdef.RemoveZoneRequest{ZoneId: 0}); status != contract.StatusSuccess {
		t.Fatalf("RemoveZone: %v", status)
	}
	if two := simZone(t, c, 200); two != 2 {
		t.Fatalf("the zone after removing 0 = %d, want 2", two)
	}
	c.mu.Lock()
	kept := slices.Clone(c.zones)
	c.mu.Unlock()
	if !slices.Equal(kept, []uint16{1, 2}) {
		t.Fatalf("the port keeps zones %v, want [1 2]", kept)
	}
	// Mirrors chip examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp:79-118 at 043d5633.
	wantStatus(t, "UpdateTwoDCartesianZone of zone 9", camZonePort{c}.UpdateTwoDCartesianZone(ctx, 9, zmdef.TwoDCartesianZoneStruct{}), contract.StatusNotFound)
	if err := (camZonePort{c}).UpdateTwoDCartesianZone(ctx, 2, zmdef.TwoDCartesianZoneStruct{}); err != nil {
		t.Fatal(err)
	}

	sens := uint8(5)
	for _, trig := range []zmdef.ZoneTriggerControlStruct{
		{ZoneId: 1, InitialDuration: 3, AugmentationDuration: 3, MaxDuration: 4, BlindDuration: 2, Sensitivity: &sens},
		{ZoneId: 2, InitialDuration: 2, AugmentationDuration: 0, MaxDuration: 10, BlindDuration: 1, Sensitivity: &sens},
	} {
		if _, status := simInvoke(zones, zmdef.CmdCreateOrUpdateTrigger, zmdef.CreateOrUpdateTriggerRequest{Trigger: trig}); status != contract.StatusSuccess {
			t.Fatalf("CreateOrUpdateTrigger %d: %v", trig.ZoneId, status)
		}
	}
	motion, actionStopped, timeout := uint8(zmdef.ZoneEventTriggeredReasonMotion), uint8(zmdef.ZoneEventStoppedReasonActionStopped), uint8(zmdef.ZoneEventStoppedReasonTimeout)

	// Mirrors chip examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp:318-338 at 043d5633:
	// a zone's first trigger is its ZoneTriggered event; a second one
	// advances the detected duration by the augmentation (:345-359) and
	// emits nothing.
	if err := f.applyCameraPipeCommand(ctx, `{"Name":"ZoneTriggered","ZoneId":[1,2]}`); err != nil {
		t.Fatal(err)
	}
	wantZone(t, rec, zmdef.EventZoneTriggered, 1, motion)
	wantZone(t, rec, zmdef.EventZoneTriggered, 2, motion)
	if err := f.applyCameraPipeCommand(ctx, `{"Name":"ZoneTriggered","ZoneId":1}`); err != nil {
		t.Fatal(err)
	}
	rec.none(t)

	// Mirrors chip examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp:271-283 at 043d5633:
	// a zone stops ActionStopped once its detected duration has elapsed —
	// here at TriggerDetectedDuration, a second before the camera-app's
	// `>` (BD-chip-CameraApp-Simulation).
	fake.Advance(time.Second)
	rec.none(t)
	fake.Advance(time.Second)
	wantZone(t, rec, zmdef.EventZoneStopped, 2, actionStopped)
	// Mirrors chip examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp:341-343 at 043d5633:
	// a trigger in the blind duration is ignored.
	if err := f.applyCameraPipeCommand(ctx, `{"Name":"ZoneTriggered","ZoneId":2}`); err != nil {
		t.Fatal(err)
	}
	rec.none(t)
	// Mirrors chip examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp:284-293 at 043d5633:
	// zone 1, augmented to six seconds, stops Timeout past its four-second
	// MaxDuration.
	fake.Advance(2 * time.Second)
	rec.none(t)
	fake.Advance(time.Second)
	wantZone(t, rec, zmdef.EventZoneStopped, 1, timeout)

	// Mirrors chip examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp:253-268, :299-304 at 043d5633:
	// a context is dropped when its blind duration has run out, and the
	// timer stops with the last one.
	fake.Advance(2 * time.Second)
	c.mu.Lock()
	contexts, timer := len(c.triggers), c.timer
	c.mu.Unlock()
	if contexts != 0 || timer != nil || fake.Pending() != 0 {
		t.Fatalf("after the blind durations: %d contexts, timer %v, %d pending", contexts, timer, fake.Pending())
	}
	if err := f.applyCameraPipeCommand(ctx, `{"Name":"ZoneTriggered","ZoneId":[2]}`); err != nil {
		t.Fatal(err)
	}
	wantZone(t, rec, zmdef.EventZoneTriggered, 2, motion)

	// Mirrors chip examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp:310-312 at 043d5633:
	// a zone without a trigger is not triggered.
	if _, status := simInvoke(zones, zmdef.CmdRemoveTrigger, zmdef.RemoveTriggerRequest{ZoneId: 2}); status != contract.StatusSuccess {
		t.Fatalf("RemoveTrigger: %v", status)
	}
	c.mu.Lock()
	contexts = len(c.triggers)
	c.mu.Unlock()
	if contexts != 0 {
		t.Fatalf("%d trigger contexts after RemoveTrigger, want none", contexts)
	}
	if err := f.applyCameraPipeCommand(ctx, `{"Name":"ZoneTriggered","ZoneId":2}`); err == nil {
		t.Fatal("a zone without a trigger was triggered")
	}
	rec.none(t)
	if err := (camZonePort{c}).UpdateTrigger(ctx, zmdef.ZoneTriggerControlStruct{ZoneId: 1}); err != nil {
		t.Fatal(err)
	}
}

// TestCameraSimChime: PlayChimeSound on a disabled chime answers SUCCESS
// from the cluster, the manager's own PlayChimeSound FAILURE; three sounds
// are installed.
func TestCameraSimChime(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	chime := c.chime.Chime()
	// Mirrors chip examples/camera-app/linux/src/clusters/chime/chime-manager.cpp:52-63 at 6170af84.
	if _, status := simInvoke(chime.Underlying(), chimedef.CmdPlayChimeSound, chimedef.PlayChimeSoundRequest{}); status != contract.StatusSuccess {
		t.Fatalf("PlayChimeSound on an enabled chime: %v", status)
	}
	// A disabled chime's PlayChimeSound succeeds in the cluster
	// (ChimeCluster.cpp:263-266) and never reaches the manager, whose own
	// check answers FAILURE.
	off := false
	if err := chime.Set(t.Context(), chimedef.Patch{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if _, status := simInvoke(chime.Underlying(), chimedef.CmdPlayChimeSound, chimedef.PlayChimeSoundRequest{}); status != contract.StatusSuccess {
		t.Fatalf("PlayChimeSound on a disabled chime: %v, want SUCCESS from the cluster", status)
	}
	wantStatus(t, "the manager's PlayChimeSound while disabled", camChimePort{c}.PlayChimeSound(context.Background(), 0), contract.StatusFailure)
	// Mirrors chip examples/camera-app/linux/include/clusters/chime/chime-manager.h:41-45 at 6170af84.
	if got := chime.Get(t.Context()).InstalledChimeSounds; len(got) != 3 || got[2].Name != "Star Wars Door Chime" {
		t.Fatalf("InstalledChimeSounds = %+v", got)
	}
}

// TestCameraSimAppPipeRefusals: the app-pipe commands the camera refuses
// or drops.
func TestCameraSimAppPipeRefusals(t *testing.T) {
	t.Parallel()
	if err := (&fleet{}).applyCameraPipeCommand(t.Context(), `{"Name":"ZoneTriggered","ZoneId":1}`); err == nil {
		t.Fatal("a camera command without --camera-sim was applied")
	}
	c, _, _ := simCamera(t, cameraOptions{})
	f := &fleet{camera: c}
	for _, line := range []string{
		`{"Name":"SetHardPrivacyModeOn"}`,
		`{"Name":"ZoneTriggered","ZoneId":"one"}`,
		`{"Name":"ZoneTriggered"`,
	} {
		if err := f.applyCameraPipeCommand(t.Context(), line); err == nil {
			t.Fatalf("%s was applied", line)
		}
	}
	// The AvAnalysis commands are logged and dropped (no AvAnalysis
	// cluster in the matter.js snapshot; BD-chip-CameraApp-Simulation).
	for _, name := range []string{"AmbientContextTriggered", "AvAnalysisSessionStart", "AvAnalysisPerceivedContext", "AvAnalysisSessionEnd"} {
		if !isCameraPipeCommand(name) {
			t.Fatalf("%s is not a camera command", name)
		}
		if err := f.applyCameraPipeCommand(t.Context(), `{"Name":"`+name+`"}`); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if isCameraPipeCommand("SetOnOff") {
		t.Fatal("SetOnOff is a camera command")
	}
}

// TestCameraSimStaleRecordingEndLeavesTheNewRecording, on the push
// transport: the end of a manual recording that fires after a second
// ManuallyTriggerTransport re-armed it ends nothing; the re-armed end
// does.
func TestCameraSimStaleRecordingEndLeavesTheNewRecording(t *testing.T) {
	t.Parallel()
	c, _, rec := simCamera(t, cameraOptions{})
	simRestorePush(t, c, simConnections())
	port := camPushPort{c}
	ctx := context.Background()
	if err := port.SetTransportStatus(ctx, []uint16{3}, padef.TransportStatusActive); err != nil {
		t.Fatal(err)
	}
	var ends heldTimers
	c.mu.Lock()
	c.transports[3].stop.after = ends.after
	c.mu.Unlock()
	reason := padef.TriggerActivationReasonUserInitiated
	for range 2 {
		if err := port.ManuallyTriggerTransport(ctx, 3, reason, nil); err != nil {
			t.Fatal(err)
		}
	}
	wantPush(t, rec, padef.EventPushTransportBegin, 3, 1)
	ends.fire(t, 0)
	rec.none(t)
	ends.fire(t, 1)
	wantPush(t, rec, padef.EventPushTransportEnd, 3, 1)
}

// TestCameraSimPushEventsKeepTheirOrder: a transport set Active and
// Inactive back to back, many times, reports each Begin before its End.
// (The events' CMAF session number is the port's at emission, which runs
// after the transitions here; the order is what this asserts.)
func TestCameraSimPushEventsKeepTheirOrder(t *testing.T) {
	t.Parallel()
	c, _, rec := simCamera(t, cameraOptions{})
	simRestorePush(t, c, simConnections())
	port := camPushPort{c}
	ctx := context.Background()
	const rounds = 24 // the recorder buffers 64 events
	for range rounds {
		if err := port.SetTransportStatus(ctx, []uint16{1}, padef.TransportStatusActive); err != nil {
			t.Fatal(err)
		}
		if err := port.SetTransportStatus(ctx, []uint16{1}, padef.TransportStatusInactive); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2 * rounds {
		want := padef.EventPushTransportBegin
		if i%2 == 1 {
			want = padef.EventPushTransportEnd
		}
		if e := rec.next(t); e.cluster != padef.ClusterID || e.event != want {
			t.Fatalf("event %d: 0x%02X of cluster 0x%04X, want 0x%02X", i, e.event, e.cluster, want)
		}
	}
}
