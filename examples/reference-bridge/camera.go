// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp (connectedhomeip) — the protocol fixes its steps.

// Structure: parallel to examples/camera-app/linux/src/clusters/camera-avsettingsuserlevel-mgmt/camera-avsettingsuserlevel-manager.cpp (connectedhomeip) — the protocol fixes its steps.

// Structure: parallel to examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp (connectedhomeip) — pin lifts are followed function by function.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	avdef "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	chimedef "thingfabric.dev/go-fabric/cluster/spec/chime"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// Parts of this file are ported from connectedhomeip:
//   - examples/camera-app/linux/src/clusters/camera-avsettingsuserlevel-mgmt/camera-avsettingsuserlevel-manager.cpp: the moves of the digital zoom;
//   - examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp: the timers of a zone's trigger;
//   - examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp: the rules cited below.

// --camera-sim (TESTING ONLY): a Camera and a Chime for the certification
// harness's camera families (WEBRTCP, AVSM, PAVST, AVSUM, ZONEMGMT, CHIME),
// a simulation of connectedhomeip's camera-app (examples/camera-app/), whose
// camera the cases were written against; a citation without a commit is at
// 043d5633, the harness pin. Nothing is captured, encoded or
// sent: every port answers the way the camera-app's managers answer and
// keeps the state they keep, and a WebRTC offer gets a synthetic answer
// but no ICE candidate, connection or media (camera_webrtc.go).
//
//   - "camera" is a Camera (camera-app endpoint 1, device type ma_camera,
//     camera-app.matter): CameraAvStreamManagement with every feature the
//     camera-app's HAL reports (camera-app.cpp
//     CreateAndInitializeCameraAVStreamMgmt; camera-device.cpp's
//     GetCameraSupports* all true, Has* all true), its capabilities from
//     camera-device.h:44-91 and camera-device.cpp:2437-2596, and the
//     camera-app's available streams (camera-device.cpp
//     InitializeVideoStreams, InitializeAudioStreams,
//     InitializeSnapshotStreams); WebRtcTransportProvider (the session the
//     webrtc-provider-manager.cpp HandleSolicitOffer builds, deferred with
//     --camera-deferred-offer as LinuxDeviceOptions.cameraDeferredOffer
//     says); PushAvStreamTransport over the node's TLS clusters
//     (--tls-sim); CameraAvSettingsUserLevelManagement with DPTZ, MPAN,
//     MTILT, MZOOM and MPRESETS, five presets, pan and tilt -90..90 and
//     zoom 75 (camera-app.cpp:47-73, camera-device.h:87-91); ZoneManagement
//     with TWODCART, PERZONESENS, USERDEFINED and FOCUSZONES, ten zones and
//     sensitivity 1..10 (camera-app.cpp:75-96, camera-device.h:72-74).
//   - "chime" is a Chime with the three sounds the camera-app had at
//     6170af84 (chime-manager.h:41-45), on its camera endpoint; at 043d5633
//     it serves none. The Camera device type lists no Chime, so here it is a
//     device of its own, where the CHIME family finds it by device type.
//
// The camera's and the chime's state — the allocated streams, the
// priorities and settings of the stream management, the camera's
// position, presets and DPTZ streams, the push transports, the chime's
// SelectedChime and Enabled — is the module's: the node persists every
// nonvolatile attribute of the servers it built and restores it before
// it serves them (cluster/camera/doc.go), so a daemon restarted on the
// same --db keeps it, as the camera-app keeps it in its KVS. The
// simulation takes a restored allocation or transport back from the
// servers' change (adoptAllocations, adoptTransports).
//
// The camera-app's switches the cases pass (their CI arguments):
// --camera-deferred-offer answers SolicitOffer with DeferredOffer true;
// --camera-test-videosrc gives CaptureSnapshot an image (a generated
// JPEG at the requested resolution), where without it the camera-app has
// no video device and the capture fails; --camera-test-audiosrc changes
// nothing observable here (no audio is captured).
//
// The app pipe: SetHardPrivacyModeOn {"Value": bool}, ZoneTriggered
// {"ZoneId": id | [ids]} (the zone manager's trigger timing,
// zone-manager.cpp OnZoneTriggeredEvent and OnZoneTriggerTimeout, and the
// push transports' motion trigger), and AvAnalysisSessionEnd, which the
// camera-app hands to its AvAnalysis cluster — not served here (no
// AvAnalysis cluster in the matter.js snapshot), so it is logged and
// dropped.

// The camera-app's capabilities (camera-device.h at 043d5633:
// kMinResolutionHeight :55, kMinBitRateBps :65, kMaxBitRateBps :66).
const (
	camMaxContentBufferSize   uint32 = 4096
	camMaxNetworkBandwidthBps uint32 = 128000000
	camMaxConcurrentEncoders  uint8  = 1
	camMaxEncodedPixelRate    uint32 = 248832000
	camMinWidth, camMinHeight uint16 = 640, 360
	cam720Width, cam720Height uint16 = 1280, 720
	camMaxWidth, camMaxHeight uint16 = 1920, 1080
	camSnapshotFrameRate      uint16 = 30
	camMaxVideoFrameRate      uint16 = 120
	cam60fps, cam30fps        uint16 = 60, 30
	camMinVideoFrameRate      uint16 = 15
	camMinBitRate             uint32 = 500000
	camMaxBitRate             uint32 = 2000000
	camKeyFrameInterval       uint16 = 4000
	camSpeakerMinLevel        uint8  = 1
	camSpeakerMaxLevel        uint8  = 254
	camMicrophoneMinLevel     uint8  = 1
	camMicrophoneMaxLevel     uint8  = 254
	camMaxChannelCount        uint8  = 8
	camMaxZones               uint8  = 10
	camMaxUserDefinedZones    uint8  = 10
	camSensitivityMax         uint8  = 10
	camPanMin, camPanMax      int16  = -90, 90
	camTiltMin, camTiltMax    int16  = -90, 90
	camZoomMax                uint8  = 75
	camMaxPresets             uint8  = 5
	// camZoneTimerPeriod is the zone manager's trigger timer
	// (zone-manager.h:27 kTimerPeriod, one second).
	camZoneTimerPeriod = time.Second
)

// cameraOptions are the camera-app switches the daemon mirrors.
type cameraOptions struct {
	deferredOffer, testVideoSource, testAudioSource bool
}

// demoCamera is the --camera-sim pair: the camera and the chime, and the
// simulation behind their ports.
type demoCamera struct {
	logger  *slog.Logger
	surface surface.Policies
	opts    cameraOptions
	// clk paces the zone manager's trigger timer, a triggered push
	// transport's recording and the PTZ movement; the system clock,
	// a fake one in the tests.
	clk clock.Clock

	camera *device.Camera
	chime  *device.Chime

	mu deviceMutex
	// videos and audios are the camera-app's available streams
	// (camera-device.cpp InitializeVideoStreams, InitializeAudioStreams);
	// snapshots every snapshot stream id it made (AddSnapshotStream).
	videos    []camAvailableVideo
	audios    []camAvailableAudio
	snapshots map[uint16]bool
	// zones are the zone ids the zone manager holds, triggers the
	// running trigger contexts (zone-manager.h ZoneTriggerContext).
	zones    []uint16
	triggers []*camTriggerContext
	timer    clock.Timer
	// tickBase and ticks place the trigger timer's ticks on the second
	// grid from the first trigger (zone-manager.cpp's periodic one-second
	// timer), so they do not drift by the work each tick does.
	tickBase time.Time
	ticks    int
	// transports are the push transports and their CMAF session numbers.
	transports map[uint16]*camTransport
	// pushEvents carries the push transports' Begin and End to the
	// server in the order the transitions happened.
	pushEvents orderedQueue
	// privacyEvents carries the privacy modes' changes to the sessions and
	// the push transports in their order.
	privacyEvents orderedQueue
	// frameRate serialises syncFrameRate.
	frameRate sync.Mutex
	// sessionStreams are the streams each WebRTC session counted
	// (camera_webrtc.go acquireStreams), fingerprint the camera's DTLS
	// certificate fingerprint its answers carry.
	sessionStreams map[uint16]camSessionStreams
	fingerprint    string
	// signals are the WebRTC sessions' shared answer state
	// (camera_webrtc.go sessionSignal); life is the daemon's context from
	// attach, which the camera's background signalling ends with.
	signals map[uint16]*camSessionSignal
	life    context.Context //nolint:containedctx // the daemon's lifetime, for goroutines a port starts
}

type camAvailableVideo struct {
	params    csdef.VideoStreamStruct
	allocated bool
	// viewport is the stream's own (camera-device.cpp SetViewport per
	// stream), the camera's at its allocation.
	viewport avdef.ViewportStruct
}

type camAvailableAudio struct {
	params    csdef.AudioStreamStruct
	allocated bool
}

// camTransport is a push transport of the manager (push-av-stream-manager.cpp
// mTransportMap) and the recording its PushAVTransport runs.
type camTransport struct {
	trigger   padef.TransportTriggerOptionsStruct
	session   uint64
	status    padef.TransportStatusEnum
	streaming bool
	// usage is the transport's stream usage, paused whether a privacy mode
	// covers it: it records nothing then, and triggers pass it by.
	usage  csdef.StreamUsageEnum
	paused bool
	// stop ends a triggered recording; a stale end of a recording a newer
	// begin re-armed does nothing (latestTimer).
	stop latestTimer
	// activated and detected are the last motion's activation time and
	// its detected duration (PushAVTransport mClipInfo.mActivationTime,
	// mMotionDetectedDurationS), kept while the transport is Inactive.
	activated time.Time
	detected  time.Duration
	// manual is an activation by ManuallyTriggerTransport, whose end
	// starts no blind period (mCurrentActivationByManualTrigger).
	manual bool
	// augmented and prevDetected are mHasAugmented and
	// mPreviousMotionDetectedDurationS: whether the recording was
	// augmented, and its detected duration before the last augmentation.
	// Both reset where a recording starts.
	augmented    bool
	prevDetected time.Duration
	// maxClip bounds an augmented recording (mMaxClipDurationS).
	maxClip time.Duration
}

// camTriggerContext is the zone manager's ZoneTriggerContext.
type camTriggerContext struct {
	trigger          zmdef.ZoneTriggerControlStruct
	blind            bool
	detectedDuration uint32
	prevDetected     uint32
	sinceInitial     uint32
	remainingBlind   uint32
	count            int
}

// newDemoCamera returns the camera simulation; devices builds the
// endpoints.
func newDemoCamera(policies surface.Policies, opts cameraOptions, logger *slog.Logger) *demoCamera {
	c := &demoCamera{
		logger: logger, surface: policies, opts: opts, clk: clock.System{},
		snapshots: map[uint16]bool{}, transports: map[uint16]*camTransport{},
	}
	c.videos = []camAvailableVideo{
		{params: camVideo(1, camMinVideoFrameRate, cam60fps, camMinWidth, camMinHeight, cam720Width, cam720Height)},
		{params: camVideo(2, cam60fps, camMaxVideoFrameRate, cam720Width, cam720Height, camMaxWidth, camMaxHeight)},
		{params: camVideo(3, camMinVideoFrameRate, camMaxVideoFrameRate, camMinWidth, camMinHeight, camMaxWidth, camMaxHeight)},
	}
	c.audios = []camAvailableAudio{
		{params: csdef.AudioStreamStruct{AudioStreamId: 1, StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus, ChannelCount: 1, SampleRate: 48000, BitRate: 20000, BitDepth: 24}},
		{params: csdef.AudioStreamStruct{AudioStreamId: 2, StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus, ChannelCount: 2, SampleRate: 48000, BitRate: 32000, BitDepth: 24}},
		{params: csdef.AudioStreamStruct{AudioStreamId: 3, StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus, ChannelCount: camMaxChannelCount, SampleRate: 48000, BitRate: 64000, BitDepth: 24}},
	}
	// InitializeSnapshotStreams: one available stream, id 0.
	c.snapshots[0] = false
	return c
}

func camVideo(id, minFPS, maxFPS, minW, minH, maxW, maxH uint16) csdef.VideoStreamStruct {
	off := false
	return csdef.VideoStreamStruct{
		VideoStreamId: id, StreamUsage: csdef.StreamUsageLiveView, VideoCodec: csdef.VideoCodecH264,
		MinFrameRate: minFPS, MaxFrameRate: maxFPS,
		MinResolution: csdef.VideoResolutionStruct{Width: minW, Height: minH}, MaxResolution: csdef.VideoResolutionStruct{Width: maxW, Height: maxH},
		MinBitRate: camMinBitRate, MaxBitRate: camMaxBitRate, KeyFrameInterval: camKeyFrameInterval,
		WatermarkEnabled: &off, OsdEnabled: &off,
	}
}

// attach hands the camera the daemon's life; call it before devices.
func (c *demoCamera) attach(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.life = ctx
}

// adoptAllocations takes the allocated streams the stream management
// holds back into the simulation: the ones the node's persister restored
// (a host-set change) are the available streams' again, as the camera-app
// marks a stream it loads as allocated.
func (c *demoCamera) adoptAllocations(st csdef.State) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range st.AllocatedVideoStreams {
		for i := range c.videos {
			if c.videos[i].params.VideoStreamId == s.VideoStreamId {
				c.videos[i].allocated = true
			}
		}
	}
	for _, s := range st.AllocatedAudioStreams {
		for i := range c.audios {
			if c.audios[i].params.AudioStreamId == s.AudioStreamId {
				c.audios[i].allocated = true
			}
		}
	}
	for _, s := range st.AllocatedSnapshotStreams {
		c.snapshots[s.SnapshotStreamId] = true
	}
}

// adoptTransports takes the push transports the server holds back into
// the simulation: one the node's persister restored (a host-set change)
// is the camera's again, as the camera-app makes a transport for each
// connection its server restored (push-av-stream-manager.cpp:832-901).
func (c *demoCamera) adoptTransports(conns []padef.TransportConfigurationStruct) {
	modes := c.privacyModes()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range conns {
		if _, ok := c.transports[conn.ConnectionId]; ok {
			continue
		}
		t := &camTransport{status: conn.TransportStatus}
		if conn.TransportOptions != nil {
			t.trigger, t.usage = conn.TransportOptions.TriggerOptions, csdef.StreamUsageEnum(conn.TransportOptions.StreamUsage)
		}
		t.paused = modes.covers(t.usage)
		c.transports[conn.ConnectionId] = t
	}
}

// devices builds the camera and the chime.
func (c *demoCamera) devices(ctx context.Context) ([]node.Endpoint, error) {
	if c.camera == nil {
		if err := c.build(ctx); err != nil {
			return nil, err
		}
	}
	return []node.Endpoint{c.camera, c.chime}, nil
}

//nolint:funlen // one declaration per cluster of the camera
func (c *demoCamera) build(ctx context.Context) error {
	// The stream management (camera-app.cpp:173-344).
	var avs csdef.Patch
	maxHDR := cam30fps
	sensor := csdef.VideoSensorParamsStruct{SensorWidth: camMaxWidth, SensorHeight: camMaxHeight, MaxFps: camMaxVideoFrameRate, MaxHdrfps: &maxHDR}
	minViewport := csdef.VideoResolutionStruct{Width: camMinWidth, Height: camMinHeight}
	// The rate-distortion point at the minimum bit rate (camera-device.cpp:2498 at 043d5633).
	rdt := []csdef.RateDistortionTradeOffPointsStruct{{Codec: csdef.VideoCodecH264, Resolution: minViewport, MinBitRate: camMinBitRate}}
	audioCaps := csdef.AudioCapabilitiesStruct{
		MaxNumberOfChannels:  camMaxChannelCount,
		SupportedCodecs:      []csdef.AudioCodecEnum{csdef.AudioCodecOpus, csdef.AudioCodecAacLc},
		SupportedSampleRates: []uint32{48000, 32000}, SupportedBitDepths: []uint8{24, 32},
	}
	speakerCaps := audioCaps
	no, yes := false, true
	snapshotCaps := []csdef.SnapshotCapabilitiesStruct{
		// RequiresHardwareEncoder is "RequiresEncodedPixels == true": the
		// capability without encoded pixels names no encoder.
		{Resolution: minViewport, MaxFrameRate: camSnapshotFrameRate, ImageCodec: csdef.ImageCodecJpeg, RequiresEncodedPixels: false},
		{Resolution: csdef.VideoResolutionStruct{Width: cam720Width, Height: cam720Height}, MaxFrameRate: camSnapshotFrameRate, ImageCodec: csdef.ImageCodecJpeg, RequiresEncodedPixels: true, RequiresHardwareEncoder: &yes},
	}
	// GetSupportedStreamUsages (camera-device.cpp:2591-2596 at 043d5633).
	usages := []csdef.StreamUsageEnum{csdef.StreamUsageLiveView, csdef.StreamUsageRecording, csdef.StreamUsageAnalysis}
	twoWay := csdef.TwoWayTalkSupportTypeFullDuplex
	maxEncoders, pixelRate, buffer, bandwidth := camMaxConcurrentEncoders, camMaxEncodedPixelRate, camMaxContentBufferSize, camMaxNetworkBandwidthBps
	infrared := false
	avs.MaxConcurrentEncoders, avs.MaxEncodedPixelRate, avs.VideoSensorParams = &maxEncoders, &pixelRate, &sensor
	avs.NightVisionUsesInfrared, avs.MinViewportResolution, avs.RateDistortionTradeOffPoints = &infrared, &minViewport, &rdt
	avs.MaxContentBufferSize, avs.MicrophoneCapabilities, avs.SpeakerCapabilities = &buffer, &audioCaps, &speakerCaps
	avs.TwoWayTalkSupport, avs.SnapshotCapabilities, avs.MaxNetworkBandwidth = &twoWay, &snapshotCaps, &bandwidth
	avs.CurrentFrameRate, avs.SupportedStreamUsages = new(uint16(0)), &usages // no stream runs yet
	if avs.StreamUsagePriorities == nil {
		avs.StreamUsagePriorities = &usages
	}
	defaultBool := func(p **bool) {
		if *p == nil {
			*p = &no
		}
	}
	for _, p := range []**bool{
		&avs.HdrModeEnabled, &avs.SoftRecordingPrivacyModeEnabled, &avs.SoftLivestreamPrivacyModeEnabled,
		&avs.SpeakerMuted, &avs.MicrophoneMuted, &avs.MicrophoneAgcEnabled, &avs.LocalVideoRecordingEnabled,
		&avs.LocalSnapshotRecordingEnabled, &avs.StatusLightEnabled, &avs.ImageFlipHorizontal, &avs.ImageFlipVertical,
	} {
		defaultBool(p)
	}
	// The hard privacy switch is the camera's, not kept (camera-device.h:470).
	avs.HardPrivacyModeOn = &no
	if avs.NightVision == nil {
		off := csdef.TriStateAutoOff
		avs.NightVision, avs.NightVisionIllum = &off, &off
	}
	if avs.Viewport == nil {
		vp := csdef.ViewportStruct{X1: 0, Y1: 0, X2: camMaxWidth, Y2: camMaxHeight}
		avs.Viewport = &vp
	}
	speakerMin, speakerMax, micMin, micMax := camSpeakerMinLevel, camSpeakerMaxLevel, camMicrophoneMinLevel, camMicrophoneMaxLevel
	avs.SpeakerMinLevel, avs.SpeakerMaxLevel, avs.MicrophoneMinLevel, avs.MicrophoneMaxLevel = &speakerMin, &speakerMax, &micMin, &micMax
	if avs.SpeakerVolumeLevel == nil {
		avs.SpeakerVolumeLevel = &speakerMin
	}
	if avs.MicrophoneVolumeLevel == nil {
		avs.MicrophoneVolumeLevel = &micMin
	}
	if avs.ImageRotation == nil {
		rot := uint16(0)
		avs.ImageRotation = &rot
	}
	if avs.StatusLightBrightness == nil {
		medium := csdef.ThreeLevelAutoMedium
		avs.StatusLightBrightness = &medium
	}
	// A kept allocation is the available stream's again.
	if avs.AllocatedVideoStreams != nil {
		for _, s := range *avs.AllocatedVideoStreams {
			for i := range c.videos {
				if c.videos[i].params.VideoStreamId == s.VideoStreamId {
					c.videos[i].allocated = true
				}
			}
		}
	}
	if avs.AllocatedAudioStreams != nil {
		for _, s := range *avs.AllocatedAudioStreams {
			for i := range c.audios {
				if c.audios[i].params.AudioStreamId == s.AudioStreamId {
					c.audios[i].allocated = true
				}
			}
		}
	}
	if avs.AllocatedSnapshotStreams != nil {
		for _, s := range *avs.AllocatedSnapshotStreams {
			c.snapshots[s.SnapshotStreamId] = true
		}
	}
	avsFeatures := csdef.FeatureAudio | csdef.FeatureVideo | csdef.FeatureSnapshot | csdef.FeaturePrivacy | csdef.FeatureSpeaker |
		csdef.FeatureImageControl | csdef.FeatureWatermark | csdef.FeatureOnScreenDisplay | csdef.FeatureLocalStorage |
		csdef.FeatureHighDynamicRange | csdef.FeatureNightVision

	// The camera's pan, tilt and zoom (camera-app.cpp:47-73).
	var avset avdef.Patch
	panMin, panMax, tiltMin, tiltMax, zoomMax, maxPresets := camPanMin, camPanMax, camTiltMin, camTiltMax, camZoomMax, camMaxPresets
	avset.PanMin, avset.PanMax, avset.TiltMin, avset.TiltMax, avset.ZoomMax, avset.MaxPresets = &panMin, &panMax, &tiltMin, &tiltMax, &zoomMax, &maxPresets
	avsetFeatures := avdef.FeatureDigitalPtz | avdef.FeatureMechanicalPan | avdef.FeatureMechanicalTilt | avdef.FeatureMechanicalZoom | avdef.FeatureMechanicalPresets

	// The zones (camera-app.cpp:75-94).
	var zm zmdef.Patch
	maxZones, maxUser, sensMax := camMaxZones, camMaxUserDefinedZones, camSensitivityMax
	twoDMax := zmdef.TwoDCartesianVertexStruct{X: camMaxWidth - 1, Y: camMaxHeight - 1}
	zm.MaxZones, zm.MaxUserDefinedZones, zm.SensitivityMax, zm.TwoDCartesianMax = &maxZones, &maxUser, &sensMax, &twoDMax
	// With PERZONESENS the sensitivity is each trigger's: the cluster
	// serves no Sensitivity ("!PERZONESENS"), and the camera-app's
	// SetSensitivity (camera-app.cpp:96) sets nothing a controller reads.
	zm.Sensitivity = nil
	zmFeatures := zmdef.FeatureTwoDimensionalCartesianZone | zmdef.FeaturePerZoneSensitivity | zmdef.FeatureUserDefined | zmdef.FeatureFocusZones

	// The push transports: the module restores the kept ones
	// (adoptTransports).
	var push padef.Patch

	cam, err := device.NewCamera(ctx, c.options("camera", "Camera"),
		csdef.Declare{
			Features: avsFeatures, Initial: avs,
			VideoStreamPort: camVideoPort{c}, AudioStreamPort: camAudioPort{c}, SnapshotStreamPort: camSnapshotPort{c}, SnapshotCapturePort: camCapturePort{c},
		},
		// The camera app's session bound, kMaxConcurrentWebRTCSessions
		// (connectedhomeip examples/camera-app/linux/src/clusters/
		// webrtc-provider/webrtc-provider-manager.cpp:39 at 043d5633),
		// counted and refused by the kit's server (issue #590).
		wpdef.Declare{ProviderPort: camProviderPort{c}, MaxSessions: camMaxWebRTCSessions},
		// camera-app.matter's PushAvStreamTransport, featureMap 3:
		// PERZONESENS and METADATA.
		padef.Declare{Features: padef.FeaturePerZoneSensitivity | padef.FeatureMetadata, Initial: push, PushTransportPort: camPushPort{c}},
		avdef.Declare{Features: avsetFeatures, Initial: avset, MechanicalPTZ: camPTZ{c}, DigitalPTZ: camPTZ{c}},
		zmdef.Declare{Features: zmFeatures, Initial: zm, ZonePort: camZonePort{c}},
	)
	if err != nil {
		return fmt.Errorf("camera: %w", err)
	}
	c.camera = cam

	// The chime (chime-manager.h:41-45 at 6170af84; the chime server's defaults).
	chime, err := device.NewChime(ctx, c.options("chime", "Chime"), chimedef.Declare{ChimePort: camChimePort{c}})
	if err != nil {
		return fmt.Errorf("chime: %w", err)
	}
	c.chime = chime

	// A restore is the host-set change the node's persister makes before
	// it serves the camera; a command's change the ports made already.
	cam.CameraAvStreamManagement().OnChanged(func(ctx context.Context, st csdef.State, ch contract.Change) {
		if ch.Origin == contract.OriginHostSet {
			c.adoptAllocations(st)
		}
	})
	cam.PushAvStreamTransport().OnChanged(func(ctx context.Context, st padef.State, ch contract.Change) {
		if ch.Origin == contract.OriginHostSet {
			c.adoptTransports(st.CurrentConnections)
		}
	})
	// A change of a privacy mode reaches the WebRTC sessions and the push
	// transports it covers (privacyChanged), in the order of the changes and
	// apart from the write that made it; a change of the allocated streams
	// moves CurrentFrameRate.
	cam.CameraAvStreamManagement().OnChanged(func(ctx context.Context, st csdef.State, ch contract.Change) {
		if slices.ContainsFunc(ch.Attributes, isPrivacyMode) {
			modes := camPrivacy{hard: st.HardPrivacyModeOn, recording: st.SoftRecordingPrivacyModeEnabled, livestream: st.SoftLivestreamPrivacyModeEnabled}
			c.privacyEvents.post(func() { c.privacyChanged(ctx, modes) })
		}
		if slices.Contains(ch.Attributes, csdef.AttrAllocatedVideoStreams) {
			c.syncFrameRate(ctx)
		}
	})
	return nil
}

func (c *demoCamera) options(key, name string) device.Options {
	o := bridged(key, name)
	o.Surface = c.surface
	o.Logger = c.logger // the daemon's logger; the provider's signal lines among them (#596 B)
	return o
}

// camChimeSounds are the camera-app's sounds (chime-manager.h:41-45 at 6170af84).
func camChimeSounds() []chimedef.ChimeSoundStruct {
	return []chimedef.ChimeSoundStruct{
		{ChimeId: 0, Name: "Basic Door Chime"},
		{ChimeId: 1, Name: "Enhanced Door Chime"},
		{ChimeId: 2, Name: "Star Wars Door Chime"},
	}
}

// statusErr is a port refusal with the status the camera-app's manager
// answers.
func statusErr(status contract.Status, format string, args ...any) error {
	return spec.Errorf(status, "camera-sim: "+format, args...)
}

// --- CameraAvStreamManagement (camera-av-stream-manager.cpp) ---------------

type camVideoPort struct{ c *demoCamera }

// VideoStreamAllocate is the manager's VideoStreamAllocate (camera-av-stream-manager.cpp:356-419):
// DYNAMIC_CONSTRAINT_ERROR when no available stream is compatible, an
// allocated compatible stream reused, else an unused compatible one if
// the encoders allow it, RESOURCE_EXHAUSTED otherwise.
func (p camVideoPort) VideoStreamAllocate(ctx context.Context, args csdef.VideoStreamStruct) (uint16, error) {
	c := p.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.ContainsFunc(c.videos, func(v camAvailableVideo) bool { return camVideoCompatible(v.params, args) }) {
		return 0, statusErr(contract.StatusDynamicConstraintError, "no available video stream is compatible")
	}
	host := c.camera.CameraAvStreamManagement().Host()
	if id, ok := host.ReusableVideoStreamID(args); ok {
		return id, nil
	}
	for i := range c.videos {
		if c.videos[i].allocated || !camVideoCompatible(c.videos[i].params, args) {
			continue
		}
		rate := uint32(args.MaxFrameRate) * uint32(args.MaxResolution.Height) * uint32(args.MaxResolution.Width)
		if !host.ResourceAvailable(rate, true) {
			return 0, statusErr(contract.StatusResourceExhausted, "no encoder for the stream")
		}
		c.videos[i].allocated = true
		vp := c.camera.CameraAvStreamManagement().Get(ctx).Viewport
		c.videos[i].viewport = avdef.ViewportStruct{X1: vp.X1, Y1: vp.Y1, X2: vp.X2, Y2: vp.Y2}
		return c.videos[i].params.VideoStreamId, nil
	}
	return 0, statusErr(contract.StatusResourceExhausted, "no compatible video stream is free")
}

// VideoStreamAllocated hands a new stream to the DPTZ streams with the
// camera's viewport (camera-av-stream-manager.cpp:404-407, the AVSUM
// manager's VideoStreamAllocated).
func (p camVideoPort) VideoStreamAllocated(ctx context.Context, stream csdef.VideoStreamStruct, action csdef.StreamAllocationAction) {
	if action != csdef.StreamNewAllocation {
		return
	}
	vp := p.c.camera.CameraAvStreamManagement().Get(ctx).Viewport
	if err := p.c.camera.CameraAvSettingsUserLevelManagement().Host().AddMoveCapableVideoStream(ctx, stream.VideoStreamId, avdef.ViewportStruct{X1: vp.X1, Y1: vp.Y1, X2: vp.X2, Y2: vp.Y2}); err != nil {
		p.c.logger.Warn("camerasim.dptzadd", slog.Any("err", err))
	}
}

// camVideoCompatible is VideoStream::IsCompatible
// (camera-device-interface.h:51-62).
func camVideoCompatible(s, in csdef.VideoStreamStruct) bool {
	return s.VideoCodec == in.VideoCodec && s.MinFrameRate <= in.MinFrameRate && s.MaxFrameRate >= in.MaxFrameRate &&
		s.MinResolution.Width <= in.MinResolution.Width && s.MinResolution.Height <= in.MinResolution.Height &&
		s.MaxResolution.Width >= in.MaxResolution.Width && s.MaxResolution.Height >= in.MaxResolution.Height &&
		s.MinBitRate <= in.MinBitRate && s.MaxBitRate >= in.MaxBitRate && in.KeyFrameInterval != 0
}

// VideoStreamModify is the manager's VideoStreamModify (camera-av-stream-manager.cpp:473-498).
func (p camVideoPort) VideoStreamModify(_ context.Context, id uint16, _, _ *bool) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	for _, v := range p.c.videos {
		if v.params.VideoStreamId == id && v.allocated {
			return nil
		}
	}
	return statusErr(contract.StatusNotFound, "video stream %d", id)
}

// VideoStreamDeallocate is the manager's VideoStreamDeallocate (camera-av-stream-manager.cpp:500-521).
func (p camVideoPort) VideoStreamDeallocate(ctx context.Context, id uint16) error {
	p.c.mu.Lock()
	found := false
	for i := range p.c.videos {
		if p.c.videos[i].params.VideoStreamId == id && p.c.videos[i].allocated {
			p.c.videos[i].allocated, found = false, true
		}
	}
	p.c.mu.Unlock()
	if !found {
		return statusErr(contract.StatusNotFound, "video stream %d", id)
	}
	if err := p.c.camera.CameraAvSettingsUserLevelManagement().Host().RemoveMoveCapableVideoStream(ctx, id); err != nil {
		p.c.logger.Warn("camerasim.dptzremove", slog.Any("err", err))
	}
	return nil
}

type camAudioPort struct{ c *demoCamera }

// AudioStreamAllocate is the manager's AudioStreamAllocate (camera-av-stream-manager.cpp:523-551):
// the first compatible available stream, allocated or not.
func (p camAudioPort) AudioStreamAllocate(_ context.Context, args csdef.AudioStreamStruct) (uint16, error) {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	for i := range p.c.audios {
		s := p.c.audios[i].params
		if s.AudioCodec == args.AudioCodec && s.ChannelCount >= args.ChannelCount && s.SampleRate >= args.SampleRate && s.BitDepth >= args.BitDepth {
			p.c.audios[i].allocated = true
			return s.AudioStreamId, nil
		}
	}
	return 0, statusErr(contract.StatusDynamicConstraintError, "no available audio stream is compatible")
}

// AudioStreamDeallocate is the manager's AudioStreamDeallocate (camera-av-stream-manager.cpp:553-571).
func (p camAudioPort) AudioStreamDeallocate(_ context.Context, id uint16) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	for i := range p.c.audios {
		if p.c.audios[i].params.AudioStreamId == id && p.c.audios[i].allocated {
			p.c.audios[i].allocated = false
			return nil
		}
	}
	return statusErr(contract.StatusNotFound, "audio stream %d", id)
}

type camSnapshotPort struct{ c *demoCamera }

// SnapshotStreamAllocate is the manager's SnapshotStreamAllocate
// (camera-av-stream-manager.cpp:573-673): DYNAMIC_CONSTRAINT_ERROR unless the camera's stream is
// compatible, an allocated compatible stream reused, the encoders
// checked, then a new stream with the next id (AddSnapshotStream).
func (p camSnapshotPort) SnapshotStreamAllocate(_ context.Context, args csdef.SnapshotStreamStruct) (uint16, error) {
	c := p.c
	// InitializeSnapshotStreams' stream: JPEG, 30 fps, the minimum resolution to 1080p.
	compatible := args.ImageCodec == csdef.ImageCodecJpeg && camSnapshotFrameRate <= args.FrameRate &&
		camMinWidth <= args.MinResolution.Width && camMinHeight <= args.MinResolution.Height &&
		camMaxWidth >= args.MaxResolution.Width && camMaxHeight >= args.MaxResolution.Height
	if !compatible {
		return 0, statusErr(contract.StatusDynamicConstraintError, "the snapshot stream is not compatible")
	}
	host := c.camera.CameraAvStreamManagement().Host()
	if id, ok := host.ReusableSnapshotStreamID(args); ok {
		return id, nil
	}
	rate, encoder := uint32(0), false
	if args.EncodedPixels {
		rate = uint32(args.FrameRate) * uint32(args.MaxResolution.Height) * uint32(args.MaxResolution.Width)
		encoder = args.HardwareEncoder
	}
	if !host.ResourceAvailable(rate, encoder) {
		return 0, statusErr(contract.StatusResourceExhausted, "no encoder for the snapshot stream")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	next := uint16(0)
	for id := range c.snapshots {
		next = max(next, id)
	}
	next++
	c.snapshots[next] = true
	return next, nil
}

// SnapshotStreamModify is the manager's SnapshotStreamModify (camera-av-stream-manager.cpp:675-700).
func (p camSnapshotPort) SnapshotStreamModify(_ context.Context, id uint16, _, _ *bool) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	if !p.c.snapshots[id] {
		return statusErr(contract.StatusNotFound, "snapshot stream %d", id)
	}
	return nil
}

// SnapshotStreamDeallocate is the manager's SnapshotStreamDeallocate
// (camera-av-stream-manager.cpp:702-733); the reference count is the server's check.
func (p camSnapshotPort) SnapshotStreamDeallocate(_ context.Context, id uint16) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	if !p.c.snapshots[id] {
		return statusErr(contract.StatusNotFound, "snapshot stream %d", id)
	}
	p.c.snapshots[id] = false
	return nil
}

type camCapturePort struct{ c *demoCamera }

// CaptureSnapshot returns a generated JPEG at the requested resolution,
// bounded by the camera's sensor, with --camera-test-videosrc; without it
// the camera-app has no video device to capture from and fails.
func (p camCapturePort) CaptureSnapshot(_ context.Context, _ *uint16, res csdef.VideoResolutionStruct) (csdef.CaptureSnapshotResponse, error) {
	if !p.c.opts.testVideoSource {
		return csdef.CaptureSnapshotResponse{}, statusErr(contract.StatusFailure, "no video source (the camera-app captures from /dev/video0 without --camera-test-videosrc)")
	}
	w, h := min(max(res.Width, 1), camMaxWidth), min(max(res.Height, 1), camMaxHeight)
	img := image.NewGray(image.Rect(0, 0, int(w), int(h)))
	for y := range int(h) {
		for x := range int(w) {
			img.SetGray(x, y, color.Gray{Y: uint8((x + y) % 256)}) //nolint:gosec // a test pattern
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 50}); err != nil {
		return csdef.CaptureSnapshotResponse{}, err
	}
	return csdef.CaptureSnapshotResponse{Data: buf.Bytes(), ImageCodec: csdef.ImageCodecJpeg, Resolution: csdef.VideoResolutionStruct{Width: w, Height: h}}, nil
}

// --- WebRtcTransportProvider (webrtc-provider-manager.cpp) -----------------

type camProviderPort struct{ c *demoCamera }

// camSession is HandleSolicitOffer's and HandleProvideOffer's session:
// the request's peer and streams, the first of each list as the
// former single id.
func camSession(args wpdef.OfferArgs) wpdef.WebRTCSessionStruct {
	s := wpdef.WebRTCSessionStruct{
		Id: args.SessionID, PeerNodeId: args.PeerNodeID, PeerEndpointId: args.OriginatingEndpointID,
		StreamUsage: args.StreamUsage, FabricIndex: args.FabricIndex,
		VideoStreamId: camFirst(args.VideoStreams), AudioStreamId: camFirst(args.AudioStreams),
	}
	if args.MetadataEnabled != nil {
		s.MetadataEnabled = *args.MetadataEnabled
	}
	if args.VideoStreams != nil && len(*args.VideoStreams) > 0 {
		v := slices.Clone(*args.VideoStreams)
		s.VideoStreams = &v
	}
	if args.AudioStreams != nil && len(*args.AudioStreams) > 0 {
		a := slices.Clone(*args.AudioStreams)
		s.AudioStreams = &a
	}
	return s
}

func camFirst(ids *[]uint16) *spec.Nullable[uint16] {
	n := spec.NullOf[uint16]()
	if ids != nil && len(*ids) > 0 {
		n = spec.Nullable[uint16]{Value: (*ids)[0]}
	}
	return &n
}

// camMaxWebRTCSessions is the provider manager's capacity
// (webrtc-provider-manager.cpp:39 kMaxConcurrentWebRTCSessions), the
// declaration's MaxSessions: the kit's server refuses a session over it
// before it asks the port.
const camMaxWebRTCSessions = 5

// SolicitOffer counts the session's streams and answers DeferredOffer as
// --camera-deferred-offer says (HandleSolicitOffer,
// webrtc-provider-manager.cpp:194 at 043d5633: LinuxDeviceOptions
// cameraDeferredOffer at :238; AcquireAudioVideoStreams at :330), so a stream a
// solicited session names cannot be deallocated while the session lives.
// EndSession releases them, as for a ProvideOffer's session (issue #596 C).
// The camera's offer follows the response as the Offer command
// (offerSolicited).
func (p camProviderPort) SolicitOffer(ctx context.Context, args wpdef.OfferArgs) (wpdef.WebRTCSessionStruct, bool, error) {
	s := camSession(args)
	p.c.acquireStreams(ctx, s.Id, args.VideoStreams, args.AudioStreams)
	p.c.offerSolicited(ctx, s.Id)
	return s, p.c.opts.deferredOffer, nil
}

// ProvideOffer returns the session and answers the offer (camera_webrtc.go:
// the camera-app's HandleProvideOffer, webrtc-provider-manager.cpp:426-612,
// SetRemoteDescription and CreateAnswer at :607-608 for a new
// session and a re-offer alike): a new session counts its streams first
// (AcquireAudioVideoStreams, :598), and the Answer command follows the
// response. A re-offer — its id already in CurrentSessions — keeps what
// the session has but the peer, the usage and the streams it uses now: the
// server hands over the streams the re-offer names and, of a kind it does
// not name, the session's (webrtc-provider-manager.cpp:443-548 at 043d5633;
// TC-WEBRTCP-2.30 step 7). The new streams are counted before the former
// ones are released, so one that stays does not become free in between.
func (p camProviderPort) ProvideOffer(ctx context.Context, args wpdef.OfferArgs) (wpdef.WebRTCSessionStruct, error) {
	s, reoffer := p.c.currentSession(args.SessionID)
	if !reoffer {
		s = camSession(args)
		p.c.acquireStreams(ctx, s.Id, args.VideoStreams, args.AudioStreams)
	} else {
		metadata := s.MetadataEnabled
		s = camSession(args)
		if args.MetadataEnabled == nil {
			s.MetadataEnabled = metadata
		}
		former := p.c.takeStreams(s.Id)
		p.c.acquireStreams(ctx, s.Id, args.VideoStreams, args.AudioStreams)
		p.c.countDown(ctx, s.Id, former)
	}
	p.c.answerOffer(ctx, s.Id, args.Sdp)
	return s, nil
}

// currentSession returns the provider's CurrentSessions entry of id, a
// copy. The server calls the port outside its table lock, so the read
// does not wait on the command that asks.
func (c *demoCamera) currentSession(id uint16) (wpdef.WebRTCSessionStruct, bool) {
	p := c.camera.WebRtcTransportProvider().Host()
	if p == nil {
		return wpdef.WebRTCSessionStruct{}, false
	}
	for _, s := range p.Sessions() {
		if s.Id == id {
			return s, true
		}
	}
	return wpdef.WebRTCSessionStruct{}, false
}

func (camProviderPort) ProvideAnswer(context.Context, uint16, string) error { return nil }

func (camProviderPort) ProvideIceCandidates(context.Context, uint16, []wpdef.ICECandidateStruct) error {
	return nil
}

// EndSession releases the session's streams: the camera-app's
// HandleEndSession → CleanupSession → ReleaseAudioVideoStreams
// (webrtc-provider-manager.cpp:725-736, :1142). The server calls it for
// the EndSession command, a session CurrentSessions refused, a removed
// fabric and a gone peer.
func (p camProviderPort) EndSession(ctx context.Context, id uint16, _ wpdef.WebRTCEndReasonEnum) error {
	p.c.sessionEnded(ctx, id)
	return nil
}

// --- PushAvStreamTransport (push-av-stream-manager.cpp) --------------------

type camPushPort struct{ c *demoCamera }

// The push transports follow the camera-app's PushAvStreamTransportManager
// and PushAVTransport (push-av-stream-manager.cpp:245-480,
// pushav-transport.cpp:563-605, :791-932) without a recorder or uploader:
// a continuous transport begins when set Active and ends when set
// Inactive; a triggered one — the ManuallyTriggerTransport command, or a
// ZoneTriggered motion for a motion transport — begins on an Active
// transport and ends after its InitialDuration. Begin and end are the
// server's PushTransportBegin and PushTransportEnd events
// (NotifyTransportStarted, NotifyTransportStopped); each begin is a new
// CMAF session.

func (p camPushPort) AllocatePushTransport(_ context.Context, id uint16, _ datatype.FabricIndex, options padef.TransportOptionsStruct, _ padef.TLSCredentials) error {
	modes := p.c.privacyModes()
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	p.c.transports[id] = &camTransport{
		trigger: options.TriggerOptions, status: padef.TransportStatusInactive,
		usage: csdef.StreamUsageEnum(options.StreamUsage), paused: modes.covers(csdef.StreamUsageEnum(options.StreamUsage)),
	}
	return nil
}

// DeallocatePushTransport ends the recording first: its PushTransportEnd
// is reported after the connection left, by its session number.
func (p camPushPort) DeallocatePushTransport(ctx context.Context, id uint16) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	if t, ok := p.c.transports[id]; ok {
		p.c.endTransportLocked(ctx, id)
		t.stop.stopLocked()
	}
	delete(p.c.transports, id)
	return nil
}

// ModifyPushTransport takes the new trigger and usage. A usage a privacy
// mode covers pauses the transport at once; one it no longer covers resumes
// it once the command is through (push-av-stream-manager.cpp:395-406 at
// 043d5633).
func (p camPushPort) ModifyPushTransport(ctx context.Context, id uint16, options padef.TransportOptionsStruct, _ padef.TLSCredentials) error {
	modes := p.c.privacyModes()
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	t, ok := p.c.transports[id]
	if !ok {
		return nil
	}
	t.trigger, t.usage = options.TriggerOptions, csdef.StreamUsageEnum(options.StreamUsage)
	switch covered := modes.covers(t.usage); {
	case covered:
		p.c.pauseLocked(ctx, id, t)
	case t.paused:
		later := context.WithoutCancel(ctx) // runs after the call returned
		p.c.privacyEvents.post(func() { p.c.privacyChanged(later, p.c.privacyModes()) })
	}
	return nil
}

// SetTransportStatus is the manager's SetTransportStatus (push-av-stream-manager.cpp:417-480): no
// Active while a privacy mode is on (INVALID_IN_STATE).
func (p camPushPort) SetTransportStatus(ctx context.Context, ids []uint16, status padef.TransportStatusEnum) error {
	if status == padef.TransportStatusActive {
		if av := p.c.camera.CameraAvStreamManagement().Host(); av != nil {
			if hard, rec, live := av.PrivacyModes(); hard || rec || live {
				return statusErr(contract.StatusInvalidInState, "a privacy mode is on")
			}
		}
	}
	for _, id := range ids {
		p.c.mu.Lock()
		t, ok := p.c.transports[id]
		if !ok || t.status == status {
			p.c.mu.Unlock()
			continue
		}
		t.status = status
		continuous := t.trigger.TriggerType == padef.TransportTriggerTypeContinuous
		// A motion within its detected duration before the transport
		// went Active starts the recording for the rest of it
		// (pushav-transport.cpp:904-929).
		var rest time.Duration
		if t.trigger.TriggerType == padef.TransportTriggerTypeMotion && !t.activated.IsZero() {
			rest = t.detected - clock.Since(p.c.clk, t.activated)
		}
		p.c.mu.Unlock()
		switch {
		case status == padef.TransportStatusActive && continuous:
			p.c.beginTransport(ctx, id, nil, 0)
		case status == padef.TransportStatusActive && rest > 0:
			automation := padef.TriggerActivationReasonAutomation
			p.c.beginTransport(ctx, id, &automation, rest)
		case status == padef.TransportStatusInactive:
			p.c.endTransport(ctx, id)
		}
	}
	return nil
}

func (p camPushPort) ManuallyTriggerTransport(ctx context.Context, id uint16, reason padef.TriggerActivationReasonEnum, tc *padef.TransportMotionTriggerTimeControlStruct) error {
	p.c.mu.Lock()
	t, ok := p.c.transports[id]
	if !ok {
		p.c.mu.Unlock()
		return statusErr(contract.StatusNotFound, "connection %d", id)
	}
	active := t.status == padef.TransportStatusActive && !t.paused
	d, maxClip := time.Second, time.Second
	if tc != nil {
		d = time.Duration(max(tc.InitialDuration, 1)) * time.Second
		maxClip = max(time.Duration(tc.MaxDuration)*time.Second, d)
	}
	if active {
		// A manual activation (HandleTriggerDetected with the manual
		// flag, pushav-transport.cpp:421-479).
		t.activated, t.detected, t.manual, t.maxClip = p.c.clk.Now(), d, true, maxClip
		t.augmented, t.prevDetected = false, 0
	}
	p.c.mu.Unlock()
	if active {
		p.c.beginTransport(ctx, id, &reason, d)
	}
	return nil
}

// beginTransport starts a transport's recording: a new CMAF session and
// PushTransportBegin; a triggered one ends after d.
func (c *demoCamera) beginTransport(ctx context.Context, id uint16, reason *padef.TriggerActivationReasonEnum, d time.Duration) {
	c.mu.Lock()
	t, ok := c.transports[id]
	if !ok || t.paused {
		c.mu.Unlock()
		return
	}
	trigger := t.trigger.TriggerType
	already := t.streaming
	if !already {
		t.streaming = true
		t.session++
	}
	if d > 0 {
		if t.stop.after == nil {
			t.stop.after = c.afterFunc
		}
		armed := context.WithoutCancel(ctx) // runs after the call returned: its values, not its cancellation
		t.stop.armLocked(d, func(gen uint64) { c.endTriggered(armed, id, t, gen) })
	}
	if !already {
		session := t.session
		// Posted under c.mu: the queue keeps the transitions' order.
		c.pushEvents.post(func() {
			if err := c.pushTransport().TransportStarted(ctx, id, trigger, reason, &session); err != nil {
				c.logger.Info("camerasim.pushbegin", slog.Uint64("connection", uint64(id)), slog.Any("err", err))
			}
		})
	}
	c.mu.Unlock()
}

// afterFunc arms f on the camera's clock, in latestTimer's shape.
func (c *demoCamera) afterFunc(d time.Duration, f func()) func() bool {
	return c.clk.AfterFunc(d, f).Stop
}

// endTriggered is a triggered recording's timer: it ends the recording of
// transport t armed as gen, and nothing when t was deallocated or a newer
// begin re-armed it since. It ends it in the critical section that took
// gen: a begin that re-arms after the take is not ended with it.
func (c *demoCamera) endTriggered(ctx context.Context, id uint16, t *camTransport, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.transports[id] == t && t.stop.takeLocked(gen) {
		c.endTransportLocked(ctx, id)
	}
}

// endTransport ends a transport's recording: PushTransportEnd.
func (c *demoCamera) endTransport(ctx context.Context, id uint16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endTransportLocked(ctx, id)
}

// endTransportLocked is endTransport; the caller holds c.mu.
func (c *demoCamera) endTransportLocked(ctx context.Context, id uint16) {
	t, ok := c.transports[id]
	if !ok || !t.streaming {
		return
	}
	t.streaming = false
	t.stop.stopLocked()
	session := t.session
	// Posted under c.mu: the queue keeps the transitions' order.
	c.pushEvents.post(func() {
		if err := c.pushTransport().TransportStopped(ctx, id, &session); err != nil {
			c.logger.Info("camerasim.pushend", slog.Uint64("connection", uint64(id)), slog.Any("err", err))
		}
	})
}

// pushTransport is the camera's push transport server's host side.
func (c *demoCamera) pushTransport() padef.Host {
	return c.camera.PushAvStreamTransport().Host()
}

// motionTriggered is the manager's HandleZoneTrigger (push-av-stream-manager.cpp:903-924): every
// Active motion transport begins with the reason Automation and ends after
// its InitialDuration.
func (c *demoCamera) motionTriggered(ctx context.Context) {
	automation := padef.TriggerActivationReasonAutomation
	now := c.clk.Now()
	c.mu.Lock()
	var ids []uint16
	var durations []time.Duration
	for id, t := range c.transports {
		if t.trigger.TriggerType != padef.TransportTriggerTypeMotion || t.paused {
			continue
		}
		var tc padef.TransportMotionTriggerTimeControlStruct
		if t.trigger.MotionTimeControl != nil {
			tc = *t.trigger.MotionTimeControl
		}
		sec := func(v uint32) time.Duration { return time.Duration(v) * time.Second }
		// Mirrors chip examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp:421-561
		// (HandleTriggerDetected) at 043d5633, whether or not the
		// transport is Active. A motion in the blind period is dropped
		// before it changes anything (pushav-transport.cpp:450-456). The
		// period begins where the recording ends, so a motion short of
		// that still counts for the clip (pushav-transport.cpp:403-419).
		if !t.manual && !t.activated.IsZero() && tc.BlindDuration > 0 {
			since := now.Sub(t.activated.Add(t.detected))
			if since >= 0 && since < sec(uint32(tc.BlindDuration)) {
				continue
			}
		}
		// A new activation once the detected duration is over (pushav-transport.cpp:458-478 at 043d5633,
		// augmented and the previous duration reset, pushav-transport.cpp:426-437); else
		// the recording is augmented up to the maximum, but only if it
		// was not augmented yet or ran for at least the previous
		// detected duration (pushav-transport.cpp:490-505). chip compares truncated
		// whole seconds (pushav-transport.cpp:458); the durations here are whole seconds, so
		// comparing the exact elapsed time gives the same answer.
		if t.activated.IsZero() || now.Sub(t.activated) >= t.detected {
			t.activated, t.detected, t.manual = now, sec(uint32(max(tc.InitialDuration, 1))), false
			t.maxClip = sec(max(tc.MaxDuration, uint32(tc.InitialDuration)))
			t.augmented, t.prevDetected = false, 0
		} else if !t.augmented || now.Sub(t.activated) >= t.prevDetected {
			t.prevDetected = t.detected
			t.detected = min(t.detected+sec(uint32(tc.AugmentationDuration)), max(t.maxClip, t.detected))
			t.augmented = true
		}
		if t.status == padef.TransportStatusActive {
			ids, durations = append(ids, id), append(durations, t.activated.Add(t.detected).Sub(now))
		}
	}
	c.mu.Unlock()
	for i, id := range ids {
		c.beginTransport(ctx, id, &automation, durations[i])
	}
}

// TransportBusy is GetTransportBusyStatus: nothing uploads here.
func (camPushPort) TransportBusy(context.Context, uint16) bool { return false }

func (camPushPort) ValidateBandwidthLimit(context.Context, padef.StreamUsageEnum, *uint16, *uint16) error {
	return nil
}

func (p camPushPort) CMAFSessionNumber(_ context.Context, id uint16) (uint64, bool) {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	t, ok := p.c.transports[id]
	if !ok {
		return 0, false
	}
	return t.session, true
}

// --- CameraAvSettingsUserLevelManagement -----------------------------------

// camPTZ is the camera-app's PTZ manager: a mechanical move completes two
// seconds after it starts, as the camera-app's timer mimics the physical
// movement (camera-avsettingsuserlevel-manager.cpp:76, :94, :112,
// onTimerExpiry :338-344 at 043d5633); a preset save or removal and a digital move
// take effect at once.
type camPTZ struct{ c *demoCamera }

// camMoveDuration is the camera-app's simulated movement.
const camMoveDuration = 2 * time.Second

func (p camPTZ) moved(ctx context.Context) error {
	armed := context.WithoutCancel(ctx) // runs after the call returned: its values, not its cancellation
	p.c.clk.AfterFunc(camMoveDuration, func() {
		if err := p.c.camera.CameraAvSettingsUserLevelManagement().Host().PhysicalMovementComplete(armed, nil); err != nil {
			p.c.logger.Warn("camerasim.movecomplete", slog.Any("err", err))
		}
	})
	return nil
}

func (p camPTZ) MptzSetPosition(ctx context.Context, _ avdef.MPTZStruct) error {
	return p.moved(ctx)
}

func (p camPTZ) MptzRelativeMove(ctx context.Context, _ avdef.MPTZStruct) error {
	return p.moved(ctx)
}

func (p camPTZ) MptzMoveToPreset(ctx context.Context, _ uint8, _ avdef.MPTZStruct) error {
	return p.moved(ctx)
}
func (camPTZ) MptzSavePreset(context.Context, uint8) error   { return nil }
func (camPTZ) MptzRemovePreset(context.Context, uint8) error { return nil }

// camViewportLimits is the camera-app's GetViewportLimits
// (camera-avsettingsuserlevel-manager.cpp:144-163 at 043d5633): the
// smallest and largest viewport at a stream's aspect ratio, from the
// minimum viewport and the sensor, in integer arithmetic with
// ceil(a/b) as (a+b-1)/b.
func camViewportLimits(stream csdef.VideoResolutionStruct) (minW, minH, maxW, maxH int) {
	sw, sh := int(stream.Width), int(stream.Height)
	ceil := func(a, b int) int { return (a + b - 1) / b }
	minW = max(int(camMinWidth), ceil(int(camMinHeight)*sw, sh))
	minH = ceil(minW*sh, sw)
	maxW = min(int(camMaxWidth), int(camMaxHeight)*sw/sh)
	maxH = ceil(maxW*sh, sw)
	return min(minW, maxW), min(minH, maxH), maxW, maxH
}

// camAspect is the camera-app's aspect ratio to two places, in float.
func camAspect(w, h uint16) float32 {
	return float32(math.Floor(float64(float32(w)/float32(h)*100))) / 100
}

// DptzSetViewport sets an allocated stream's viewport: inside the
// stream's viewport limits, at the stream's aspect ratio to two places,
// CONSTRAINT_ERROR otherwise
// (camera-avsettingsuserlevel-manager.cpp:167-214 at 043d5633; the size
// check :180-190, the aspect check :194-206).
func (p camPTZ) DptzSetViewport(_ context.Context, id uint16, vp avdef.ViewportStruct) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	for i := range p.c.videos {
		v := &p.c.videos[i]
		if v.params.VideoStreamId == id && v.allocated {
			w, h := vp.X2-vp.X1, vp.Y2-vp.Y1
			minW, minH, maxW, maxH := camViewportLimits(v.params.MaxResolution)
			if int(w) < minW || int(h) < minH || int(w) > maxW || int(h) > maxH {
				return statusErr(contract.StatusConstraintError, "viewport %dx%d", w, h)
			}
			if camAspect(w, h) != camAspect(v.params.MaxResolution.Width, v.params.MaxResolution.Height) {
				return statusErr(contract.StatusConstraintError, "viewport %dx%d has not the stream's aspect ratio", w, h)
			}
			v.viewport = vp
			return nil
		}
	}
	return statusErr(contract.StatusNotFound, "video stream %d", id)
}

// DptzRelativeMove is the camera-app's DPTZRelativeMove
// (camera-avsettingsuserlevel-manager.cpp:216-311 at 043d5633), in its
// int arithmetic: the size clamped to the viewport limits (:252-253),
// the deltas added to the origin (:255-262), a zoom that shrinks the area
// by the percentage for a positive delta and grows it for a negative one
// (:272) at the stream's aspect ratio to two places, about the centre
// (:264-292), then the origin clamped so the viewport stays on the sensor
// with its size kept (:296-297). A stream not allocated is NOT_FOUND
// (:309-310).
func (p camPTZ) DptzRelativeMove(_ context.Context, req avdef.DptzRelativeMoveRequest) (avdef.ViewportStruct, error) {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	for i := range p.c.videos {
		v := &p.c.videos[i]
		if v.params.VideoStreamId != req.VideoStreamId || !v.allocated {
			continue
		}
		st := v.params.MaxResolution
		minW, minH, maxW, maxH := camViewportLimits(st)
		x1, y1 := int(v.viewport.X1), int(v.viewport.Y1)
		width, height := int(v.viewport.X2)-x1, int(v.viewport.Y2)-y1
		streamAR := camAspect(st.Width, st.Height)
		width, height = min(max(width, minW), maxW), min(max(height, minH), maxH)
		if req.DeltaX != nil {
			x1 += int(*req.DeltaX)
		}
		if req.DeltaY != nil {
			y1 += int(*req.DeltaY)
		}
		if req.ZoomDelta != nil && *req.ZoomDelta != 0 {
			z := int(*req.ZoomDelta)
			orig := uint32(width) * uint32(height) //nolint:gosec // the limits keep both inside the sensor
			d := orig * uint32(max(z, -z)) / 100   //nolint:gosec // |z| ≤ 100
			area := orig - d
			if z < 0 {
				area = orig + d
			}
			newW := int(math.Round(float64(float32(math.Sqrt(float64(float32(area) * streamAR))))))
			newH := int(float32(newW) / streamAR)
			newW, newH = min(max(newW, minW), maxW), min(max(newH, minH), maxH)
			cx, cy := x1+width/2, y1+height/2
			x1, y1 = cx-newW/2, cy-newH/2
			width, height = newW, newH
		}
		x1 = min(max(x1, 0), int(camMaxWidth)-width)
		y1 = min(max(y1, 0), int(camMaxHeight)-height)
		vp := avdef.ViewportStruct{
			X1: uint16(x1), Y1: uint16(y1), X2: uint16(x1 + width), Y2: uint16(y1 + height), //nolint:gosec // clamped to the sensor
		}
		v.viewport = vp
		return vp, nil
	}
	return avdef.ViewportStruct{}, statusErr(contract.StatusNotFound, "video stream %d", req.VideoStreamId)
}

// --- ZoneManagement (zone-manager.cpp) -------------------------------------

type camZonePort struct{ c *demoCamera }

// CreateTwoDCartesianZone keeps the zone under the ID the server assigned
// (camera.Zones); the camera-app's zone manager chose its own
// (zone-manager.h GetNewZoneId).
func (p camZonePort) CreateTwoDCartesianZone(_ context.Context, id uint16, _ zmdef.TwoDCartesianZoneStruct) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	p.c.zones = append(p.c.zones, id)
	return nil
}

func (p camZonePort) UpdateTwoDCartesianZone(_ context.Context, id uint16, _ zmdef.TwoDCartesianZoneStruct) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	if !slices.Contains(p.c.zones, id) {
		return statusErr(contract.StatusNotFound, "zone %d", id)
	}
	return nil
}

func (p camZonePort) RemoveZone(_ context.Context, id uint16) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	p.c.zones = slices.DeleteFunc(p.c.zones, func(z uint16) bool { return z == id })
	return nil
}

func (camZonePort) CreateTrigger(context.Context, zmdef.ZoneTriggerControlStruct) error { return nil }

func (camZonePort) UpdateTrigger(context.Context, zmdef.ZoneTriggerControlStruct) error { return nil }

func (p camZonePort) RemoveTrigger(_ context.Context, id uint16) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	p.c.triggers = slices.DeleteFunc(p.c.triggers, func(t *camTriggerContext) bool { return t.trigger.ZoneId == id })
	return nil
}

// zoneTriggered is the app pipe's ZoneTriggered: the zone manager's
// OnZoneTriggeredEvent for each zone (zone-manager.cpp:307-366) and the
// push transports' motion trigger (HandleZoneTrigger).
func (c *demoCamera) zoneTriggered(ctx context.Context, ids []uint16) error {
	zones := c.camera.ZoneManagement().Host()
	var errs []error
	for _, id := range ids {
		trigger, ok := c.triggerFor(ctx, id)
		if !ok {
			errs = append(errs, fmt.Errorf("zone %d has no trigger", id))
			continue
		}
		c.mu.Lock()
		i := slices.IndexFunc(c.triggers, func(t *camTriggerContext) bool { return t.trigger.ZoneId == id })
		if i < 0 {
			c.triggers = append(c.triggers, &camTriggerContext{
				trigger: trigger, detectedDuration: trigger.InitialDuration, prevDetected: trigger.InitialDuration,
				remainingBlind: trigger.BlindDuration, count: 1,
			})
			if c.timer == nil {
				c.tickBase, c.ticks = c.clk.Now(), 1
				// The ticks run after the trigger returned: its values,
				// not its cancellation.
				armed := context.WithoutCancel(ctx)
				c.timer = c.clk.AfterFunc(camZoneTimerPeriod, func() { c.zoneTick(armed) })
			}
			c.mu.Unlock()
			errs = append(errs, zones.ZoneTriggered(ctx, id, zmdef.ZoneEventTriggeredReasonMotion))
			continue
		}
		t := c.triggers[i]
		if !t.blind {
			t.count++
			if t.count <= 2 || t.sinceInitial > t.prevDetected {
				t.prevDetected = t.detectedDuration
				t.detectedDuration += t.trigger.AugmentationDuration
			}
		}
		c.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (c *demoCamera) triggerFor(ctx context.Context, zoneID uint16) (zmdef.ZoneTriggerControlStruct, bool) {
	for _, t := range c.camera.ZoneManagement().Get(ctx).Triggers {
		if t.ZoneId == zoneID {
			return t, true
		}
	}
	return zmdef.ZoneTriggerControlStruct{}, false
}

// zoneTick is OnZoneTriggerTimeout (zone-manager.cpp:246-305). ctx is the
// triggering command's, without its cancellation.
func (c *demoCamera) zoneTick(ctx context.Context) {
	type stopped struct {
		zone   uint16
		reason zmdef.ZoneEventStoppedReasonEnum
	}
	var stops []stopped
	c.mu.Lock()
	period := uint32(camZoneTimerPeriod / time.Second)
	kept := c.triggers[:0]
	for _, t := range c.triggers {
		if t.blind {
			// A BlindDuration of 0, which the schema allows, ends the blind
			// period at its first tick rather than wrapping to 2^32-1 s.
			if t.remainingBlind > 0 {
				t.remainingBlind--
			}
			if t.remainingBlind > 0 {
				kept = append(kept, t)
			}
			continue
		}
		t.sinceInitial += period
		switch {
		case t.sinceInitial >= t.detectedDuration:
			// The camera-app stops a second later (zone-manager.cpp:274,
			// `>`), at the very end of what TC-ZONEMGMT-2.4 step 3b
			// allows (InitialDuration + 1 s from the ZoneTriggered
			// report, TC_ZONEMGMT_2_4.py:279-285); the zone stays
			// triggered for TriggerDetectedDuration here.
			stops = append(stops, stopped{t.trigger.ZoneId, zmdef.ZoneEventStoppedReasonActionStopped})
			t.blind = true
		case t.sinceInitial > t.trigger.MaxDuration:
			stops = append(stops, stopped{t.trigger.ZoneId, zmdef.ZoneEventStoppedReasonTimeout})
			t.blind = true
		}
		kept = append(kept, t)
	}
	c.triggers = kept
	if len(c.triggers) > 0 {
		c.ticks++
		c.timer = c.clk.AfterFunc(clock.Until(c.clk, c.tickBase.Add(time.Duration(c.ticks)*camZoneTimerPeriod)), func() { c.zoneTick(ctx) })
	} else {
		c.timer = nil
	}
	c.mu.Unlock()
	for _, s := range stops {
		if err := c.camera.ZoneManagement().Host().ZoneStopped(ctx, s.zone, s.reason); err != nil {
			c.logger.Warn("camerasim.zonestopped", slog.Any("err", err))
		}
	}
}

// --- Chime (chime-manager.cpp at 6170af84) ---------------------------------

type camChimePort struct{ c *demoCamera }

func (camChimePort) InstalledChimeSounds(_ context.Context) ([]chimedef.ChimeSoundStruct, error) {
	return camChimeSounds(), nil
}

// PlayChimeSound fails while the chime is disabled (chime-manager.cpp:52-63 at 6170af84).
func (p camChimePort) PlayChimeSound(ctx context.Context, _ uint8) error {
	if !p.c.chime.Chime().Get(ctx).Enabled {
		return statusErr(contract.StatusFailure, "the chime is disabled")
	}
	return nil
}

// --- the app pipe ------------------------------------------------------------

// cameraPipeCommand is a camera-app app-pipe command
// (CameraAppCommandDelegate.cpp).
type cameraPipeCommand struct {
	Name   string          `json:"Name"`
	Value  *bool           `json:"Value"`
	ZoneID json.RawMessage `json:"ZoneId"`
}

// isCameraPipeCommand names the commands cameraPipeCommand decodes.
func isCameraPipeCommand(name string) bool {
	switch name {
	case "SetHardPrivacyModeOn", "ZoneTriggered", "AmbientContextTriggered",
		"AvAnalysisSessionStart", "AvAnalysisPerceivedContext", "AvAnalysisSessionEnd":
		return true
	}
	return false
}

// apply carries out a camera-app command.
func (c *demoCamera) apply(ctx context.Context, cmd cameraPipeCommand) error {
	switch cmd.Name {
	case "SetHardPrivacyModeOn":
		if cmd.Value == nil {
			return errors.New("SetHardPrivacyModeOn needs Value")
		}
		on := *cmd.Value
		return c.camera.CameraAvStreamManagement().Set(ctx, csdef.Patch{HardPrivacyModeOn: &on})
	case "ZoneTriggered":
		var ids []uint16
		var one uint16
		if err := json.Unmarshal(cmd.ZoneID, &ids); err != nil {
			if err := json.Unmarshal(cmd.ZoneID, &one); err != nil {
				return fmt.Errorf("ZoneTriggered: ZoneId: %w", err)
			}
			ids = []uint16{one}
		}
		err := c.zoneTriggered(ctx, ids)
		c.motionTriggered(ctx)
		return err
	default:
		// AmbientContextTriggered and the AvAnalysis commands drive the
		// camera-app's AvAnalysis cluster, which is not served here.
		c.logger.Info("camerasim.ignored", slog.String("name", cmd.Name), slog.String("why", "AvAnalysis is not in the matter.js snapshot; no cluster serves it"))
		return nil
	}
}
