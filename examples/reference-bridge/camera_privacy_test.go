// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	"thingfabric.dev/go-fabric/contract"
)

// TestCameraPrivacyCovers is the table of which mode stops which usage
// (connectedhomeip camera-avstream-controller.h:61-84 at 043d5633).
func TestCameraPrivacyCovers(t *testing.T) {
	t.Parallel()
	const live, rec, analysis, internal = csdef.StreamUsageLiveView, csdef.StreamUsageRecording, csdef.StreamUsageAnalysis, csdef.StreamUsageInternal
	for _, c := range []struct {
		modes camPrivacy
		want  map[csdef.StreamUsageEnum]bool
	}{
		{camPrivacy{}, map[csdef.StreamUsageEnum]bool{}},
		{camPrivacy{hard: true}, map[csdef.StreamUsageEnum]bool{live: true, rec: true, analysis: true, internal: true}},
		{camPrivacy{recording: true}, map[csdef.StreamUsageEnum]bool{rec: true, analysis: true}},
		{camPrivacy{livestream: true}, map[csdef.StreamUsageEnum]bool{live: true}},
	} {
		for _, usage := range []csdef.StreamUsageEnum{live, rec, analysis, internal} {
			if got := c.modes.covers(usage); got != c.want[usage] {
				t.Errorf("%+v covers %v: %v", c.modes, usage, got)
			}
		}
	}
}

// setPrivacy writes a privacy mode and waits until the camera acted on it.
func setPrivacy(t *testing.T, c *demoCamera, patch csdef.Patch) {
	t.Helper()
	if err := c.camera.CameraAvStreamManagement().Set(context.Background(), patch); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	c.privacyEvents.post(func() { close(done) })
	<-done
}

// TestCameraSimPrivacyPausesPushTransports: a mode that covers a push
// transport's usage ends its recording and keeps triggers from it; a
// continuous transport starts a new session once the mode is off, the
// recording of a trigger from before the mode is not resumed
// (PrivacyModesChanged, push-av-stream-manager.cpp:1033-1045,
// pushav-transport.cpp:443-448, :961-1009 at 043d5633).
func TestCameraSimPrivacyPausesPushTransports(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	port := camPushPort{c}
	ctx := t.Context()
	for id, o := range map[uint16]padef.TransportOptionsStruct{
		1: {StreamUsage: padef.StreamUsageRecording, TriggerOptions: padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeContinuous}},
		2: {StreamUsage: padef.StreamUsageLiveView, TriggerOptions: padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeCommand}},
	} {
		if err := port.AllocatePushTransport(ctx, id, 1, o, padef.TLSCredentials{}); err != nil {
			t.Fatal(err)
		}
	}
	state := func(id uint16) (session uint64, streaming bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.transports[id].session, c.transports[id].streaming
	}
	want := func(when string, id uint16, session uint64, streaming bool) {
		t.Helper()
		if s, on := state(id); s != session || on != streaming {
			t.Errorf("%s: transport %d has session %d, recording %v; want %d, %v", when, id, s, on, session, streaming)
		}
	}
	trigger := func() {
		t.Helper()
		if err := port.ManuallyTriggerTransport(ctx, 2, padef.TriggerActivationReasonUserInitiated, &padef.TransportMotionTriggerTimeControlStruct{InitialDuration: 60}); err != nil {
			t.Fatal(err)
		}
	}
	if err := port.SetTransportStatus(ctx, []uint16{1, 2}, padef.TransportStatusActive); err != nil {
		t.Fatal(err)
	}
	trigger()
	want("before", 1, 1, true)
	want("before", 2, 1, true)

	on, off := true, false
	setPrivacy(t, c, csdef.Patch{SoftRecordingPrivacyModeEnabled: &on})
	want("recording privacy", 1, 1, false)
	want("recording privacy", 2, 1, true)

	setPrivacy(t, c, csdef.Patch{HardPrivacyModeOn: &on})
	want("hard privacy", 2, 1, false)
	trigger()
	want("a trigger under privacy", 2, 1, false)

	setPrivacy(t, c, csdef.Patch{HardPrivacyModeOn: &off})
	want("recording privacy alone", 1, 1, false)
	want("recording privacy alone", 2, 1, false)
	trigger()
	want("a trigger after privacy", 2, 2, true)

	// A modification to a usage the mode does not cover resumes it.
	if err := port.ModifyPushTransport(ctx, 1, padef.TransportOptionsStruct{
		StreamUsage: padef.StreamUsageLiveView, TriggerOptions: padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeContinuous},
	}, padef.TLSCredentials{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the resumed transport", func() bool { s, streaming := state(1); return s == 2 && streaming })
	// And back: paused at once.
	if err := port.ModifyPushTransport(ctx, 1, padef.TransportOptionsStruct{
		StreamUsage: padef.StreamUsageRecording, TriggerOptions: padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeContinuous},
	}, padef.TLSCredentials{}); err != nil {
		t.Fatal(err)
	}
	want("modified under privacy", 1, 2, false)
	setPrivacy(t, c, csdef.Patch{SoftRecordingPrivacyModeEnabled: &off})
	want("after", 1, 3, true)
}

// TestCameraSimPrivacyEndsCoveredSessions: the recording mode leaves a
// LiveView session alone, the hard mode ends it
// (webrtc-provider-manager.cpp:1176-1206 at 043d5633).
func TestCameraSimPrivacyEndsCoveredSessions(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	provider := c.camera.WebRtcTransportProvider().Underlying().(*camera.Provider)
	provider.AttachPeerConnector(&simSignals{})
	video, audio := simStreams(t, c)
	simProvideOffer(t, c, video, audio)
	on := true
	setPrivacy(t, c, csdef.Patch{SoftRecordingPrivacyModeEnabled: &on})
	if n := len(provider.Sessions()); n != 1 {
		t.Fatalf("%d sessions under recording privacy, want 1", n)
	}
	setPrivacy(t, c, csdef.Patch{HardPrivacyModeOn: &on})
	if n := len(provider.Sessions()); n != 0 {
		t.Fatalf("%d sessions under hard privacy, want none", n)
	}
}

// TestCameraSimCurrentFrameRate: 30 frames per second while a stream is
// allocated and 0 without one, at the answer of the command
// (CurrentFrameRate, TC_AVSM_Snapshot_Simple.py:352-375 at 043d5633).
func TestCameraSimCurrentFrameRate(t *testing.T) {
	t.Parallel()
	c, _, _ := simCamera(t, cameraOptions{})
	rate := func() uint16 { return c.camera.CameraAvStreamManagement().Get(t.Context()).CurrentFrameRate }
	if got := rate(); got != 0 {
		t.Fatalf("CurrentFrameRate %d without a stream", got)
	}
	video, _ := simStreams(t, c)
	if got := rate(); got != 30 {
		t.Fatalf("CurrentFrameRate %d with a stream, want 30", got)
	}
	if _, status := simInvoke(c.camera.CameraAvStreamManagement().Underlying(), csdef.CmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: video}); status != contract.StatusSuccess {
		t.Fatalf("VideoStreamDeallocate: %v", status)
	}
	if got := rate(); got != 0 {
		t.Fatalf("CurrentFrameRate %d after the deallocation", got)
	}
}
