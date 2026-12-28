// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"cmp"
	"strconv"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
)

// The quirks of tested cameras that this package works around, each a named
// constant so the workaround is found by its name.
const (
	// keyFrameIntervalMS is the default of [Config].KeyFrameInterval: a
	// tested camera took no other value; five others from 2000 to 8000 were a
	// DynamicConstraintError. The reference camera app has it too.
	//
	// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:23-27
	// at 9df552b.
	//
	// The limitation is docs/CAMERA_LIMITATIONS.md:91 of matterjs-server ("key
	// frame intervals other than 4000 ms").
	keyFrameIntervalMS = 4000

	// defaultMaxFrameRate is the default of [Config].DefaultMaxFrameRate, which
	// applies when a request has no max_frame_rate. Without it a camera could
	// choose a rate it accepts and cannot encode: 640x480 at 90 fps was black
	// in a test.
	//
	// Mirrors matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:29-33
	// at 9df552b.
	//
	// The limitation is docs/CAMERA_LIMITATIONS.md:88 of matterjs-server.
	defaultMaxFrameRate = 30

	// currentSessionsStreamIDsTrusted is false: a tested camera reported
	// random stream ids for each WebRTC session in CurrentSessions, not the
	// streams the session uses, so a session's streams are the ids this
	// controller sent itself. The limitation is docs/CAMERA_LIMITATIONS.md:89
	// of matterjs-server at 9df552b.
	currentSessionsStreamIDsTrusted = false

	// answerDirectionsNarrowed is true: a tested camera answered a=sendrecv
	// to a section offered a=recvonly, which browsers reject, so every answer
	// is narrowed to the directions its offer allows
	// ([answerWithinOfferedDirections]) before it is passed on. The
	// limitation is docs/CAMERA_LIMITATIONS.md:90 of matterjs-server at
	// 9df552b.
	answerDirectionsNarrowed = true
)

// videoDefaults are the host's values for what no request states; 0 is this
// package's.
type videoDefaults struct {
	keyFrameInterval, maxFrameRate int
}

// orOwn fills in the package's values.
func (d videoDefaults) orOwn() videoDefaults {
	return videoDefaults{
		keyFrameInterval: cmp.Or(d.keyFrameInterval, keyFrameIntervalMS),
		maxFrameRate:     cmp.Or(d.maxFrameRate, defaultMaxFrameRate),
	}
}

// resolution is a frame size in pixels. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:14-17 at 9df552b.
type resolution struct {
	width, height int
}

// pixels is the frame's area, in int64: two uint16 sides overflow a
// 32-bit int.
func (r resolution) pixels() int64 { return int64(r.width) * int64(r.height) }

// String is the "1920x1080" spelling an error-102 bound states. Mirrors
// matterjs-server packages/ws-controller/src/camera/streamPolicy.ts:343-345
// at 9df552b.
func (r resolution) String() string {
	return strconv.Itoa(r.width) + "x" + strconv.Itoa(r.height)
}

// fitsUnder reports whether r fits under ceiling on each side.
func (r resolution) fitsUnder(ceiling resolution) bool {
	return r.width <= ceiling.width && r.height <= ceiling.height
}

// resolutionTarget is a wanted size with at least one side given; 0 leaves the
// other to the aspect ratio (the command boundary admits no 0).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:19-20
// at 9df552b.
type resolutionTarget struct {
	width, height int
}

// overlayFlag tells "off" from "not said", which a bool cannot.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/overlayPolicy.ts:9-13
// at 9df552b.
type overlayFlag uint8

// The three states of an overlay flag.
const (
	flagUnstated overlayFlag = iota
	flagOff
	flagOn
)

// flagOf states b.
func flagOf(b bool) overlayFlag {
	if b {
		return flagOn
	}
	return flagOff
}

// videoEnvelope is the shape VideoStreamAllocate takes; an unstated
// overlay flag is not sent (§11.2.8.4). Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:22-33 at 9df552b.
type videoEnvelope struct {
	overlays         overlayBounds
	codec            csdef.VideoCodecEnum
	minResolution    resolution
	maxResolution    resolution
	minFrameRate     int
	maxFrameRate     int
	minBitRate       int
	maxBitRate       int
	keyFrameInterval int
}

// videoBudgetNarrowing tells a client why it got less than it could have had:
// the ceilings the encoder budget cost it, 0 for those kept.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:35-39
// at 9df552b.
type videoBudgetNarrowing struct {
	maxFrameRate  int
	maxResolution resolution
}

// audioEnvelope is the shape AudioStreamAllocate takes. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:41-47 at
// 9df552b.
type audioEnvelope struct {
	codec        csdef.AudioCodecEnum
	channelCount int
	sampleRate   int
	bitRate      int
	bitDepth     int
}

// allocatedVideoStream is a video stream the camera reports. Its overlays
// are not defaulted: a re-allocation sends them as they are, and an absent
// flag stays absent (§11.2.6.11). Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:49-63 at 9df552b.
type allocatedVideoStream struct {
	overlays         overlayBounds
	videoStreamID    uint16
	streamUsage      csdef.StreamUsageEnum
	videoCodec       csdef.VideoCodecEnum
	minResolution    resolution
	maxResolution    resolution
	minFrameRate     int
	maxFrameRate     int
	minBitRate       int
	maxBitRate       int
	keyFrameInterval int
	referenceCount   int
}

// allocatedAudioStream is an audio stream the camera reports. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:65-74 at
// 9df552b.
type allocatedAudioStream struct {
	audioStreamID  uint16
	streamUsage    csdef.StreamUsageEnum
	audioCodec     csdef.AudioCodecEnum
	channelCount   int
	sampleRate     int
	bitRate        int
	bitDepth       int
	referenceCount int
}

// allocatedSnapshotStream is a snapshot stream the camera reports. Do not rely
// on overlays for the picture: without an encoder of its own the stream may
// show the video stream's (§11.2.8.8.6).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:76-94
// at 9df552b.
type allocatedSnapshotStream struct {
	overlays         overlayBounds
	snapshotStreamID uint16
	imageCodec       csdef.ImageCodecEnum
	minResolution    resolution
	maxResolution    resolution
	quality          int
	referenceCount   int
	// frameRate goes into the pixel rate of the stream (§11.2.6.13.3).
	frameRate int
	// encodedPixels: releasing it frees pixel rate (§11.2.6.13.8).
	encodedPixels bool
	// hardwareEncoder: releasing it frees one of MaxConcurrentEncoders
	// (§11.2.6.13.9).
	hardwareEncoder bool
}

// sessionEndCause says why a tracked session ended. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:134-135 at 9df552b, whose
// wire causes are packages/ws-client/src/models/model.ts:816-836 of
// matterjs-server at 9df552b.
type sessionEndCause string

// The causes: the five a client hears, released, which it never does, and
// signalOverflow, the module's own.
const (
	// endPeer: the camera sent End.
	endPeer sessionEndCause = "peer"
	// endOtherConnection: another connection ended the session.
	endOtherConnection sessionEndCause = "other_connection"
	// endCameraRestarted: lost in a reboot, seen by a StartUp or by a reused
	// id.
	endCameraRestarted sessionEndCause = "camera_restarted"
	// endCameraDropped: the session is gone from CurrentSessions without
	// an End.
	endCameraDropped sessionEndCause = "camera_dropped"
	// endNodeRemoved: there is no camera any more.
	endNodeRemoved sessionEndCause = "node_removed"
	// endReleased: the controller's own clean-up, for a closed owner or at
	// shutdown.
	endReleased sessionEndCause = "released"
	// endSignalOverflow: this controller ended it because its host let the
	// session's signals pile up past the mailbox's bounds; the module's
	// own, matterjs-server has no such end.
	endSignalOverflow sessionEndCause = "signal_overflow"
)

// sessionEnd is how a tracked session ended. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:137-144 at 9df552b.
type sessionEnd struct {
	cause sessionEndCause
	// reason is the camera's WebRTCEndReasonEnum (§11.4.5.2), for endPeer
	// only and only when hasReason.
	reason    uint8
	hasReason bool
	// requestedBy is the connection whose stop ended the session, for
	// endOtherConnection only.
	requestedBy string
}

// cameraSessionEnded announces the end of a session. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:146-157
// at 9df552b.
type cameraSessionEnded struct {
	sessionEnd
	sessionKey
	// sessionOwner is who established the session; the zero owner for a
	// session with no recorded one, which every camera-aware connection
	// hears of.
	sessionOwner
	// life is the ended session; nil for an id no registration named.
	life *lifecycle
}
