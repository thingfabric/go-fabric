// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"slices"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/datatype"
)

// Capabilities is what a camera endpoint states and holds: its features,
// privacy switches, video, audio and snapshot capabilities, its limits,
// the streams allocated on it and the WebRTC sessions it reports for this
// fabric. A pointer field is nil when the camera does not state it.
// Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:500-535 at
// 0bd06f2.
type Capabilities struct {
	// Features are the advertised AVSM features in bit order, nil while the
	// camera has not stated its FeatureMap.
	Features  []string
	Privacy   Privacy
	Video     VideoCapabilities
	Audio     AudioCapabilities
	Snapshot  []csdef.SnapshotCapabilitiesStruct
	Limits    Limits
	Allocated Allocated
	// Sessions is the provider's CurrentSessions, empty without a provider.
	Sessions []DeviceSession
}

// Privacy is the camera's privacy switches (§11.2.7.20 to §11.2.7.22); nil
// is a switch the camera does not have.
type Privacy struct {
	SoftRecording  *bool
	SoftLivestream *bool
	Hard           *bool
}

// VideoCapabilities is the camera's video. Codecs are the codecs of
// RateDistortionPoints, each once, in their order.
type VideoCapabilities struct {
	Sensor               *csdef.VideoResolutionStruct
	MaxFPS               *uint16
	MaxHDRFPS            *uint16
	HDRCapable           *bool
	MinViewport          *csdef.VideoResolutionStruct
	RateDistortionPoints []csdef.RateDistortionTradeOffPointsStruct
	Codecs               []csdef.VideoCodecEnum
}

// AudioCapabilities is the camera's microphone and talkback.
type AudioCapabilities struct {
	Codecs            []csdef.AudioCodecEnum
	Channels          *uint8
	SampleRates       []uint32
	BitDepths         []uint8
	TwoWayTalkSupport *csdef.TwoWayTalkSupportTypeEnum
}

// Limits is the camera's encoder and bandwidth limits and its stream
// usages.
type Limits struct {
	MaxEncodedPixelRate   *uint32
	MaxConcurrentEncoders *uint8
	MaxNetworkBandwidth   *uint32
	SupportedStreamUsages []csdef.StreamUsageEnum
	StreamUsagePriorities []csdef.StreamUsageEnum
}

// Allocated is the streams the camera reports, each marked when this
// controller allocated it in this run.
type Allocated struct {
	Video    []AllocatedVideo
	Audio    []AllocatedAudio
	Snapshot []AllocatedSnapshot
}

// AllocatedVideo is one AllocatedVideoStreams entry.
type AllocatedVideo struct {
	csdef.VideoStreamStruct
	AllocatedByUs bool
}

// AllocatedAudio is one AllocatedAudioStreams entry.
type AllocatedAudio struct {
	csdef.AudioStreamStruct
	AllocatedByUs bool
}

// AllocatedSnapshot is one AllocatedSnapshotStreams entry.
type AllocatedSnapshot struct {
	csdef.SnapshotStreamStruct
	AllocatedByUs bool
}

// capabilities reads what the camera states and holds. Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:969-1034
// at 0bd06f2.
func (m *manager) capabilities(ctx context.Context, t target) (*Capabilities, error) {
	st, err := m.requireState(ctx, t)
	if err != nil {
		return nil, err
	}
	c := capabilitiesOf(st.reported, st.features)
	for i := range c.Allocated.Video {
		c.Allocated.Video[i].AllocatedByUs = m.leases.owns(t, streamRef{StreamVideo, c.Allocated.Video[i].VideoStreamId})
	}
	for i := range c.Allocated.Audio {
		c.Allocated.Audio[i].AllocatedByUs = m.leases.owns(t, streamRef{StreamAudio, c.Allocated.Audio[i].AudioStreamId})
	}
	for i := range c.Allocated.Snapshot {
		c.Allocated.Snapshot[i].AllocatedByUs = m.leases.owns(t, streamRef{StreamSnapshot, c.Allocated.Snapshot[i].SnapshotStreamId})
	}
	if sessions, _ := m.io.readWebRTCSessions(ctx, t); sessions != nil {
		c.Sessions = sessions
	}
	return c, nil
}

// capabilitiesOf is the camera's own statement: an attribute it left out is
// nil, a list it left out is empty.
func capabilitiesOf(st avsmState, features csdef.Feature) *Capabilities {
	c := &Capabilities{
		Features: statedFeatureNames(features),
		Privacy: Privacy{
			SoftRecording:  statedValue(st, csdef.AttrSoftRecordingPrivacyModeEnabled, st.SoftRecordingPrivacyModeEnabled),
			SoftLivestream: statedValue(st, csdef.AttrSoftLivestreamPrivacyModeEnabled, st.SoftLivestreamPrivacyModeEnabled),
			Hard:           statedValue(st, csdef.AttrHardPrivacyModeOn, st.HardPrivacyModeOn),
		},
		Video: VideoCapabilities{
			MinViewport:          statedValue(st, csdef.AttrMinViewportResolution, st.MinViewportResolution),
			RateDistortionPoints: listOf(st.RateDistortionTradeOffPoints),
			Codecs:               []csdef.VideoCodecEnum{},
		},
		Audio: AudioCapabilities{
			Codecs: []csdef.AudioCodecEnum{}, SampleRates: []uint32{}, BitDepths: []uint8{},
			TwoWayTalkSupport: statedValue(st, csdef.AttrTwoWayTalkSupport, st.TwoWayTalkSupport),
		},
		Snapshot: listOf(st.SnapshotCapabilities),
		Limits: Limits{
			MaxEncodedPixelRate:   statedValue(st, csdef.AttrMaxEncodedPixelRate, st.MaxEncodedPixelRate),
			MaxConcurrentEncoders: statedValue(st, csdef.AttrMaxConcurrentEncoders, st.MaxConcurrentEncoders),
			MaxNetworkBandwidth:   statedValue(st, csdef.AttrMaxNetworkBandwidth, st.MaxNetworkBandwidth),
			SupportedStreamUsages: slices.Clone(st.SupportedStreamUsages),
			StreamUsagePriorities: slices.Clone(st.StreamUsagePriorities),
		},
		Allocated: Allocated{Video: []AllocatedVideo{}, Audio: []AllocatedAudio{}, Snapshot: []AllocatedSnapshot{}},
		Sessions:  []DeviceSession{},
	}
	if p := statedValue(st, csdef.AttrVideoSensorParams, st.VideoSensorParams); p != nil {
		hdr := features&csdef.FeatureHighDynamicRange != 0
		c.Video.Sensor = &csdef.VideoResolutionStruct{Width: p.SensorWidth, Height: p.SensorHeight}
		c.Video.MaxFPS, c.Video.MaxHDRFPS, c.Video.HDRCapable = &p.MaxFps, p.MaxHdrfps, &hdr
	}
	for _, p := range c.Video.RateDistortionPoints {
		if !slices.Contains(c.Video.Codecs, p.Codec) {
			c.Video.Codecs = append(c.Video.Codecs, p.Codec)
		}
	}
	if mic := statedValue(st, csdef.AttrMicrophoneCapabilities, st.MicrophoneCapabilities); mic != nil {
		c.Audio.Codecs, c.Audio.Channels = listOf(mic.SupportedCodecs), &mic.MaxNumberOfChannels
		c.Audio.SampleRates, c.Audio.BitDepths = listOf(mic.SupportedSampleRates), listOf(mic.SupportedBitDepths)
	}
	for i := range c.Snapshot {
		// Left out, it reads as false.
		if c.Snapshot[i].RequiresHardwareEncoder == nil {
			c.Snapshot[i].RequiresHardwareEncoder = new(bool)
		}
	}
	for _, s := range st.AllocatedVideoStreams {
		c.Allocated.Video = append(c.Allocated.Video, AllocatedVideo{VideoStreamStruct: s})
	}
	for _, s := range st.AllocatedAudioStreams {
		c.Allocated.Audio = append(c.Allocated.Audio, AllocatedAudio{AudioStreamStruct: s})
	}
	for _, s := range st.AllocatedSnapshotStreams {
		c.Allocated.Snapshot = append(c.Allocated.Snapshot, AllocatedSnapshot{SnapshotStreamStruct: s})
	}
	return c
}

// statedValue is an attribute's value, nil when the camera left the
// attribute out.
func statedValue[T any](st avsmState, id datatype.AttributeID, v T) *T {
	if !st.states(id) {
		return nil
	}
	return &v
}

// listOf is a copy of a list, empty for one left out.
func listOf[T any](v []T) []T { return append([]T{}, v...) }
