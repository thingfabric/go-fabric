// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"errors"
	"strings"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The typed errors of camera streaming, one per matterjs-server error code
// 102 to 106 (packages/ws-controller/src/types/WebSocketMessageTypes.ts:107-116
// of matterjs-server at 9df552b): [*IncompatibleError] is 102
// CameraStreamIncompatible, [*ExhaustedError] 103 CameraResourceExhausted,
// [ErrStreamInUse] 104 CameraStreamInUse, [*NotSupportedError] 105
// CameraNotSupported and [*PrivacyError] 106 CameraPrivacyMode. A host
// serving that wire protocol maps each onto its code with errors.As.

// IncompatibleReason says what ruled a stream out. Mirrors matterjs-server
// packages/ws-client/src/models/model.ts:782-808 at 9df552b.
type IncompatibleReason string

// The reasons of an [*IncompatibleError], spelled as matterjs-server's
// error-102 payload spells them.
const (
	// ReasonCodec: camera and client have no codec in common.
	ReasonCodec IncompatibleReason = "codec"
	// ReasonBounds: resolution, frame rate or bit rate;
	// [IncompatibleError.Bound] tells which if this side found out.
	ReasonBounds IncompatibleReason = "bounds"
	// ReasonFeature: see [IncompatibleError.Feature].
	ReasonFeature IncompatibleReason = "feature"
	// ReasonCapability: what the camera states about the feature is unusable,
	// as an empty list of snapshot capabilities is.
	ReasonCapability IncompatibleReason = "capability"
	// ReasonOffer: the client's own SDP offer excludes the track.
	ReasonOffer IncompatibleReason = "offer"
	// ReasonNoMedia: neither track is left.
	ReasonNoMedia IncompatibleReason = "no_media"
	// ReasonLevel: the decode level in the offer's a=fmtp line cannot be
	// read.
	ReasonLevel IncompatibleReason = "level"
)

// incompatibleMessages are the messages of the reasons. Mirrors
// matterjs-server packages/ws-controller/src/types/WebSocketMessageTypes.ts:147-155
// at 9df552b.
var incompatibleMessages = map[IncompatibleReason]string{
	ReasonCodec:      "No codec supported by both the camera and the caller",
	ReasonBounds:     "Camera cannot serve the requested stream parameters",
	ReasonFeature:    "Camera does not advertise the feature this request needs",
	ReasonCapability: "Camera states no capability this request can use",
	ReasonOffer:      "The offer does not carry this track's media to the peer",
	ReasonNoMedia:    "The request leaves no media for the session to carry",
	ReasonLevel:      "Offer states a codec level this server cannot bound a stream by",
}

// Track names the track of a session start that failed.
type Track string

// The two tracks of a session start.
const (
	TrackVideo Track = "video"
	TrackAudio Track = "audio"
)

// BoundField is the caller hint an [IncompatibleBound] names. Mirrors
// matterjs-server packages/ws-client/src/models/model.ts:766-779 at 9df552b.
type BoundField string

// The hints a bound can name: three video hints, two audio hints.
const (
	BoundMinResolution BoundField = "min_resolution"
	BoundMinFrameRate  BoundField = "min_frame_rate"
	BoundMinBitRate    BoundField = "min_bit_rate"
	BoundSampleRate    BoundField = "sample_rate"
	BoundChannelCount  BoundField = "channel_count"
)

// IncompatibleBound is the caller limit ruled out before the camera was
// asked. Mirrors matterjs-server packages/ws-client/src/models/model.ts:872-883
// at 9df552b.
type IncompatibleBound struct {
	Field BoundField
	// Requested is the caller's value as sent, a resolution as "1920x1080".
	Requested string
	// Limit is what Requested is held against: one number for a range, a list
	// for the sample rate.
	Limit string
}

// IncompatibleError is error 102. Trying again as asked does not help; Reason
// tells the client what to change.
//
// Mirrors matterjs-server packages/ws-controller/src/types/WebSocketMessageTypes.ts:119-145
// at 9df552b.
type IncompatibleError struct {
	Reason IncompatibleReason
	// Track is the track that failed; "" for [ReasonNoMedia] and for
	// commands without tracks, such as a snapshot.
	Track Track
	// Feature goes with [ReasonFeature].
	Feature string
	// Bound is the caller limit that could not be met, for [ReasonBounds]
	// only and only when it was decided before asking the camera.
	Bound *IncompatibleBound
	// Device lists the camera's codec names. When it is empty, the refusal was
	// not about them; it does not mean a camera without codecs.
	Device []string
	// Requested is the codec names the caller asked for.
	Requested []string
	// DeviceStatus is nil when the controller refused by itself.
	DeviceStatus *contract.Status
}

// Error is the reason's message.
func (e *IncompatibleError) Error() string {
	msg := incompatibleMessages[e.Reason]
	if msg == "" {
		msg = "camera stream incompatible: " + string(e.Reason)
	}
	return msg
}

// StreamKind is the kind of a camera stream.
type StreamKind string

// The three stream kinds.
const (
	StreamVideo    StreamKind = "video"
	StreamAudio    StreamKind = "audio"
	StreamSnapshot StreamKind = "snapshot"
)

// OccupyingStream is an entry of [ExhaustedError].Allocated. Its Kind need not
// be the one asked for, as video and snapshots draw on the same encoders.
//
// Mirrors matterjs-server packages/ws-controller/src/types/WebSocketMessageTypes.ts:157-174
// at 9df552b.
type OccupyingStream struct {
	Kind           StreamKind
	StreamID       uint16
	ReferenceCount int
}

// ExhaustedError is error 103: no encoder, or no pixel rate, is left.
// Allocated tells a client what it could stop.
//
// Mirrors matterjs-server packages/ws-controller/src/types/WebSocketMessageTypes.ts:185-189
// at 9df552b.
type ExhaustedError struct {
	Allocated []OccupyingStream
	// MaxEncoders is the camera's MaxConcurrentEncoders, nil when it states
	// none.
	MaxEncoders *int
	// MaxPixelRate is the camera's MaxEncodedPixelRate, nil when it states
	// none.
	MaxPixelRate *int
}

// Error is matterjs-server's message for error 103.
func (*ExhaustedError) Error() string { return "Camera has no capacity for this stream" }

// ErrStreamInUse is error 104, the answer of ReleaseStream while a session
// still uses the stream.
//
// Mirrors matterjs-server packages/ws-controller/src/types/WebSocketMessageTypes.ts:317-324
// at 9df552b.
var ErrStreamInUse = errors.New("camera: a session still uses the stream")

// ErrSessionEnded is the answer to an SDP answer or ICE candidates for a session
// that has ended: what had not been sent by then stays unsent. It is this
// controller's own finding, never a status of the camera.
//
// matterjs-server answers its error 8 to ICE candidates in that case, for a
// session its client named by key (unknownClientSessionKey, packages/ws-controller/src/server/WebSocketControllerHandler.ts:2153-2159
// at 9df552b); by id it does not look.
var ErrSessionEnded = errors.New("camera: the session has ended")

// InUseError is the [ErrStreamInUse] of one release: the stream and, when
// the camera's cached report states one above zero, its reference count.
// It matches ErrStreamInUse with errors.Is and unwraps to the camera's
// refusal. Mirrors matterjs-server
// packages/ws-controller/src/types/WebSocketMessageTypes.ts:317-324 at
// 9df552b.
type InUseError struct {
	StreamID uint16
	// ReferenceCount is the cached count; 0 when the report states none
	// above zero, since the cache can lag.
	ReferenceCount int
	cause          error
}

func (e *InUseError) Error() string { return ErrStreamInUse.Error() }

// Is makes an InUseError [ErrStreamInUse].
func (e *InUseError) Is(target error) bool { return target == ErrStreamInUse }

// Unwrap is the camera's refusal.
func (e *InUseError) Unwrap() error { return e.cause }

// NotSupportedError is error 105: the endpoint lacks clusters camera
// streaming needs. Mirrors matterjs-server
// packages/ws-controller/src/types/WebSocketMessageTypes.ts:335-341 at
// 9df552b.
type NotSupportedError struct {
	// Missing is the ids of the clusters the endpoint lacks.
	Missing []datatype.ClusterID
}

// Error is matterjs-server's message for error 105.
func (*NotSupportedError) Error() string { return "Endpoint does not support camera streaming" }

// PrivacyMode names one privacy switch of a camera. Mirrors matterjs-server
// packages/ws-client/src/models/model.ts:629-633 at 9df552b.
type PrivacyMode string

// The three privacy switches (§11.2.7.20 to §11.2.7.22).
const (
	// PrivacySoftRecording (SoftRecordingPrivacyModeEnabled) stands against
	// Recording and Analysis sessions.
	PrivacySoftRecording PrivacyMode = "soft_recording_mode_enabled"
	// PrivacySoftLivestream (SoftLivestreamPrivacyModeEnabled) stands against
	// LiveView sessions and snapshots.
	PrivacySoftLivestream PrivacyMode = "soft_livestream_mode_enabled"
	// PrivacyHard is HardPrivacyModeOn, the physical switch: it blocks every
	// session and every snapshot.
	PrivacyHard PrivacyMode = "hard_mode_on"
)

// PrivacyError is error 106: a privacy switch of the camera forbids the
// session or the snapshot. Mirrors matterjs-server
// packages/ws-controller/src/types/WebSocketMessageTypes.ts:176-183 at
// 9df552b.
type PrivacyError struct {
	// Modes is what the user would have to switch off, all of it.
	Modes []PrivacyMode
	// DeviceStatus is the status the camera answered with.
	DeviceStatus contract.Status
}

// Error is matterjs-server's message for error 106, with the modes.
func (e *PrivacyError) Error() string {
	if len(e.Modes) == 0 {
		return "Camera privacy mode is enabled"
	}
	modes := make([]string, len(e.Modes))
	for i, m := range e.Modes {
		modes[i] = string(m)
	}
	return "Camera privacy mode is enabled: " + strings.Join(modes, ", ")
}
