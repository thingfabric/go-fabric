// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package camera_test

import (
	"context"
	"errors"
	"testing"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// TestAvStreamRestoresTheAllocatedStreams: the allocated streams a store
// kept come back as AvStreamConfig takes them — the server's own, with
// their reference counts at 0 (LoadAllocatedStreams,
// CameraAVStreamManagementCluster.cpp:1946-1950) — where the host's
// SetAttributes refuses them; a list the definition refuses restores
// nothing.
func TestAvStreamRestoresTheAllocatedStreams(t *testing.T) {
	t.Parallel()
	a, _ := newChipAvStream(t)
	stream := csdef.AudioStreamStruct{AudioStreamId: 3, StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus, ChannelCount: 1, SampleRate: 48000, BitRate: 64000, BitDepth: 16, ReferenceCount: 2}
	if err := a.SetAttributes(context.Background(), specbase.Values{csdef.AttrAllocatedAudioStreams: []csdef.AudioStreamStruct{stream}}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Fatalf("SetAttributes: %v, want ErrNotHeld", err)
	}
	if err := a.RestoreAttributes(context.Background(), specbase.Values{
		csdef.AttrAllocatedAudioStreams: []csdef.AudioStreamStruct{stream},
		csdef.AttrStreamUsagePriorities: []csdef.StreamUsageEnum{csdef.StreamUsageLiveView},
	}); err != nil {
		t.Fatal(err)
	}
	got := a.AudioStreams()
	if len(got) != 1 || got[0].AudioStreamId != 3 || got[0].ReferenceCount != 0 {
		t.Fatalf("AudioStreams %+v, want stream 3 at count 0", got)
	}
	if l := readStream[[]csdef.AudioStreamStruct](t, a, csdef.AttrAllocatedAudioStreams); len(l) != 1 || l[0].ReferenceCount != 0 {
		t.Fatalf("AllocatedAudioStreams %+v", l)
	}
	broken := stream
	broken.ChannelCount = 0
	if err := a.RestoreAttributes(context.Background(), specbase.Values{csdef.AttrAllocatedAudioStreams: []csdef.AudioStreamStruct{broken}}); err == nil {
		t.Fatal("a stream outside the definition was restored")
	}
	if got := a.AudioStreams(); len(got) != 1 || got[0].ChannelCount != 1 {
		t.Fatalf("a refused restore changed the streams: %+v", got)
	}
}

// TestPushTransportRestoresItsConnections: CurrentConnections a store kept
// becomes the server's table, as PushTransportConfig.Connections does
// (LoadCurrentConnections, PushAVStreamTransportLogic.cpp:2302-2364).
func TestPushTransportRestoresItsConnections(t *testing.T) {
	t.Parallel()
	p, _ := newPush(t)
	conn := padef.TransportConfigurationStruct{ConnectionId: 9, TransportStatus: padef.TransportStatusInactive, FabricIndex: 1}
	if err := p.RestoreAttributes(context.Background(), specbase.Values{padef.AttrCurrentConnections: []padef.TransportConfigurationStruct{conn}}); err != nil {
		t.Fatal(err)
	}
	if got := p.Connections(); len(got) != 1 || got[0].ConnectionId != 9 {
		t.Fatalf("Connections %+v", got)
	}
}

// TestRestorePassesOverAnInvalidViewport: a kept Viewport outside the
// sensor leaves the configured one and the other kept values are taken
// (CameraAVStreamManagementCluster.cpp:1482-1505 at 043d5633,
// TestStartupRejectsInvalidPersistedViewport).
func TestRestorePassesOverAnInvalidViewport(t *testing.T) {
	a, _ := newChipAvStream(t)
	before := readStream[csdef.ViewportStruct](t, a, csdef.AttrViewport)
	if err := a.RestoreAttributes(context.Background(), specbase.Values{
		csdef.AttrViewport: csdef.ViewportStruct{X1: 640, Y1: 360, X2: 2560, Y2: 1440}, csdef.AttrMicrophoneMuted: true,
	}); err != nil {
		t.Fatal(err)
	}
	if vp := readStream[csdef.ViewportStruct](t, a, csdef.AttrViewport); vp != before {
		t.Errorf("Viewport %+v, want the configured %+v", vp, before)
	}
	if !readStream[bool](t, a, csdef.AttrMicrophoneMuted) {
		t.Error("the other kept values were not taken")
	}
}
