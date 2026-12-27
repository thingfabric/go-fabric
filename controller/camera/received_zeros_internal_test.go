// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"testing"
	"testing/synctest"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
)

// TestZerosACameraReports: sizes, rates and counts of 0, which the model of the
// attributes excludes and the decoder takes from a peer, end every search: no
// policy divides by them or steps by them without end. What becomes of the
// request is the camera's to say.
func TestZerosACameraReports(t *testing.T) {
	t.Parallel()
	talk := csdef.TwoWayTalkSupportTypeNotSupported
	fps := uint16(0)
	reported := csdef.State{
		VideoSensorParams:            csdef.VideoSensorParamsStruct{MaxHdrfps: &fps},
		RateDistortionTradeOffPoints: []csdef.RateDistortionTradeOffPointsStruct{{Codec: h265}, {Codec: csdef.VideoCodecH264}},
		SnapshotCapabilities:         []csdef.SnapshotCapabilitiesStruct{{}},
		MicrophoneCapabilities:       csdef.AudioCapabilitiesStruct{},
		AllocatedVideoStreams:        []csdef.VideoStreamStruct{{VideoStreamId: 1, VideoCodec: h265}},
		AllocatedAudioStreams:        []csdef.AudioStreamStruct{{AudioStreamId: 2}},
		AllocatedSnapshotStreams:     []csdef.SnapshotStreamStruct{{SnapshotStreamId: 3}},
		SupportedStreamUsages:        []csdef.StreamUsageEnum{liveView},
		StreamUsagePriorities:        []csdef.StreamUsageEnum{liveView},
		TwoWayTalkSupport:            talk,
	}
	features := csdef.FeatureAudio | csdef.FeatureVideo | csdef.FeatureSnapshot | csdef.FeatureHighDynamicRange
	for name, limits := range map[string]selectedVideoCodecLimits{
		"no limits":   {codec: h265},
		"zero limits": {codec: h265, videoCodecLimits: videoCodecLimits{maxPixels: stated(0), maxPixelsPerSecond: stated(0), maxFrameRate: stated(0), maxBitRate: stated(0)}},
		"H.264":       {codec: csdef.VideoCodecH264, videoCodecLimits: videoCodecLimits{maxPixels: stated(921600), maxPixelsPerSecond: stated(27648000)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, _, _ := managerWith(toCameraState(reported, nil, features), nil)
				_, videoErr := m.resolveVideoStream(t.Context(), videoRequest{t: tTarget, usage: liveView, limits: limits, allowEviction: true})
				_, audioErr := m.resolveAudioStream(t.Context(), audioRequest{t: tTarget, usage: liveView}, trackDemanded)
				_, snapshotErr := m.snapshot(t.Context(), snapshotArgs{t: tTarget})
				t.Logf("video %v; audio %v; snapshot %v", videoErr, audioErr, snapshotErr)
			})
		})
	}
	capabilitiesOf(avsmState{State: reported}, features)
}
