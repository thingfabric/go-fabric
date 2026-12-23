// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/datatype"
)

// camPrivacy are the camera's three privacy modes.
type camPrivacy struct{ hard, recording, livestream bool }

// covers reports whether a mode stops media of the usage: the hard one
// every usage, the recording one Recording and Analysis, the livestream one
// LiveView (camera-avstream-controller.h:61-85 at 043d5633).
func (m camPrivacy) covers(usage csdef.StreamUsageEnum) bool {
	switch usage {
	case csdef.StreamUsageRecording, csdef.StreamUsageAnalysis:
		return m.hard || m.recording
	case csdef.StreamUsageLiveView:
		return m.hard || m.livestream
	default:
		return m.hard
	}
}

func isPrivacyMode(id datatype.AttributeID) bool {
	switch id {
	case csdef.AttrHardPrivacyModeOn, csdef.AttrSoftRecordingPrivacyModeEnabled, csdef.AttrSoftLivestreamPrivacyModeEnabled:
		return true
	default:
		return false
	}
}

// privacyModes are the modes the stream management holds now.
func (c *demoCamera) privacyModes() camPrivacy {
	host := c.camera.CameraAvStreamManagement().Host()
	if host == nil {
		return camPrivacy{}
	}
	hard, recording, livestream := host.PrivacyModes()
	return camPrivacy{hard: hard, recording: recording, livestream: livestream}
}

// privacyChanged ends the WebRTC sessions the modes cover and pauses the
// covered push transports; one no longer covered goes on. Mirrors
// connectedhomeip's camera-app, webrtc-provider-manager.cpp:1176-1206 and
// push-av-stream-manager.cpp:1033-1045 at 043d5633.
func (c *demoCamera) privacyChanged(ctx context.Context, modes camPrivacy) {
	c.endCoveredSessions(ctx, modes)
	c.mu.Lock()
	var resumed []uint16
	for _, id := range slices.Sorted(maps.Keys(c.transports)) {
		t := c.transports[id]
		switch covered := modes.covers(t.usage); {
		case covered:
			c.pauseLocked(ctx, id, t)
		case t.paused:
			t.paused = false
			if t.status == padef.TransportStatusActive && t.trigger.TriggerType == padef.TransportTriggerTypeContinuous {
				resumed = append(resumed, id)
			}
		}
	}
	c.mu.Unlock()
	for _, id := range resumed {
		c.beginTransport(ctx, id, nil, 0) // a new CMAF session
	}
}

// pauseLocked ends the transport's recording and forgets its motion, so
// that one from before the privacy starts nothing after it (PushAVTransport
// SetPausedForPrivacy, pushav-transport.cpp:961-1009 at 043d5633). The
// caller holds c.mu.
func (c *demoCamera) pauseLocked(ctx context.Context, id uint16, t *camTransport) {
	if t.paused {
		return
	}
	c.endTransportLocked(ctx, id)
	t.paused = true
	t.activated, t.detected, t.manual = time.Time{}, 0, false
}

// endCoveredSessions ends each covered session with End reason PrivacyMode
// and releases its streams. The camera-app sends End asynchronously; here
// the release comes first, so a requestor that reads the counts after End
// sees them released. [camera.Provider.End] takes the session out of
// CurrentSessions.
func (c *demoCamera) endCoveredSessions(ctx context.Context, modes camPrivacy) {
	_, provider, ok := c.provider()
	if !ok {
		return
	}
	for _, s := range provider.Sessions() {
		if !modes.covers(csdef.StreamUsageEnum(s.StreamUsage)) {
			continue
		}
		c.sessionEnded(ctx, s.Id)
		if err := provider.End(c.lifeContext(), s.Id, wpdef.WebRTCEndReasonPrivacyMode); err != nil { //nolint:contextcheck // the daemon's life ends the session's end, not the privacy change that asked for it
			c.logger.Info("camerasim.privacyend", slog.Uint64("session", uint64(s.Id)), slog.Any("err", err))
		}
	}
}

// syncFrameRate sets CurrentFrameRate to the highest rate of the running
// streams, 0 without one, as UpdateCurrentVideoFrameRate
// (camera-device.cpp:2023-2038 at 043d5633). An allocated stream runs, at
// the camera-app's 30 frames per second within the stream's own bounds
// (:2085-2086).
func (c *demoCamera) syncFrameRate(ctx context.Context) {
	c.frameRate.Lock()
	defer c.frameRate.Unlock()
	streams := c.camera.CameraAvStreamManagement()
	rate := uint16(0)
	for _, s := range streams.Get(ctx).AllocatedVideoStreams {
		rate = max(rate, min(max(cam30fps, s.MinFrameRate), s.MaxFrameRate))
	}
	if err := streams.Set(ctx, csdef.Patch{CurrentFrameRate: &rate}); err != nil {
		c.logger.Warn("camerasim.framerate", slog.Any("err", err))
	}
}
