// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// CameraAvStreamManagement: a port of connectedhomeip
// src/app/clusters/camera-av-stream-management-server/tests/
// TestCameraAVStreamManagementCluster.cpp, by meaning, its 57 cases of
// 6170af84; the lines in the subtest names are that commit's, the lines in
// the comments those of 043d5633. The twelve cases 043d5633 has beyond them
// (TestSoftRecordingPrivacyModeWriteRetriedAfterStoreFailure,
// TestUnstartedClusterRejectsPersistingWrites and ten on the startup) are
// not among them. chip's ClusterTester reads, writes and invokes the cluster
// directly; here the server's MatterRead, MatterWrite and MatterInvoke do.
// The fixture and the mock delegate are chip's, each cited where it stands.
// The seven cases of TestCodegenCameraAVStreamManagementMigration are left
// out: they test connectedhomeip's move of a stored scalar from its earlier
// persistence provider to the current one, and this module has one store and
// no earlier one to move from.
package camera_test

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/datatype"
)

// The fixture's capabilities (TestCameraAVStreamManagementCluster.cpp:51-82).
func audioCapabilities() csdef.AudioCapabilitiesStruct {
	return csdef.AudioCapabilitiesStruct{
		MaxNumberOfChannels:  2,
		SupportedCodecs:      []csdef.AudioCodecEnum{csdef.AudioCodecOpus, csdef.AudioCodecAacLc},
		SupportedSampleRates: []uint32{48000, 32000},
		SupportedBitDepths:   []uint8{24, 32},
	}
}

func videoSensorParams() csdef.VideoSensorParamsStruct {
	hdr := uint16(30)
	return csdef.VideoSensorParamsStruct{SensorWidth: 1920, SensorHeight: 1080, MaxFps: 120, MaxHdrfps: &hdr}
}

func rateDistortionTradeOffPoints() []csdef.RateDistortionTradeOffPointsStruct {
	return []csdef.RateDistortionTradeOffPointsStruct{{Codec: csdef.VideoCodecH264, Resolution: csdef.VideoResolutionStruct{Width: 640, Height: 480}, MinBitRate: 10000}}
}

func snapshotCapabilities() []csdef.SnapshotCapabilitiesStruct {
	// RequiresHardwareEncoder is "RequiresEncodedPixels == true": the
	// first capability, a snapshot taken from a video stream's encoded
	// pixels without a hardware encoder, states both. chip's fixture has
	// false for both in its first entry (GetSnapshotCapabilities,
	// TestCameraAVStreamManagementCluster.cpp:78).
	f, t := false, true
	return []csdef.SnapshotCapabilitiesStruct{
		{Resolution: csdef.VideoResolutionStruct{Width: 640, Height: 480}, MaxFrameRate: 30, ImageCodec: csdef.ImageCodecJpeg, RequiresEncodedPixels: true, RequiresHardwareEncoder: &f},
		{Resolution: csdef.VideoResolutionStruct{Width: 1280, Height: 720}, MaxFrameRate: 30, ImageCodec: csdef.ImageCodecJpeg, RequiresEncodedPixels: true, RequiresHardwareEncoder: &t},
	}
}

var supportedStreamUsages = []csdef.StreamUsageEnum{csdef.StreamUsageLiveView, csdef.StreamUsageRecording}

// dummyJPEG is the first twelve bytes of the mock's image and its end
// marker (dummyImageData, TestCameraAVStreamManagementCluster.cpp:281-290).
var dummyJPEG = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 0x4A, 0x46, 0x49, 0x46, 0x00, 0x01, 0xFF, 0xD9}

// mockStreams is MockCameraAVStreamManagementDelegate
// (TestCameraAVStreamManagementCluster.cpp:148-317): one stream of each kind
// at a time, the codecs, sample rates and bit depths of the capabilities, ids
// counting from 1.
type mockStreams struct {
	mu                          sync.Mutex
	videos, audios, snapshots   int
	videoN, audioN, snapshotN   int
	allocated                   []csdef.StreamAllocationAction
	captureErr                  error
	image                       []byte
	videoModified, snapModified int
}

func (m *mockStreams) VideoStreamAllocate(_ context.Context, args csdef.VideoStreamStruct) (uint16, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.ContainsFunc(rateDistortionTradeOffPoints(), func(p csdef.RateDistortionTradeOffPointsStruct) bool { return p.Codec == args.VideoCodec }) {
		return 0, spec.Errorf(contract.StatusDynamicConstraintError, "codec")
	}
	if m.videos >= 1 {
		return 0, spec.Errorf(contract.StatusResourceExhausted, "one video stream")
	}
	m.videos++
	m.videoN++
	return uint16(m.videoN), nil //nolint:gosec // a test's counter
}

func (m *mockStreams) VideoStreamAllocated(_ context.Context, _ csdef.VideoStreamStruct, action csdef.StreamAllocationAction) {
	m.mu.Lock()
	m.allocated = append(m.allocated, action)
	m.mu.Unlock()
}

func (m *mockStreams) VideoStreamModify(context.Context, uint16, *bool, *bool) error {
	m.mu.Lock()
	m.videoModified++
	m.mu.Unlock()
	return nil
}

func (m *mockStreams) VideoStreamDeallocate(context.Context, uint16) error {
	m.mu.Lock()
	m.videos--
	m.mu.Unlock()
	return nil
}

func (m *mockStreams) AudioStreamAllocate(_ context.Context, args csdef.AudioStreamStruct) (uint16, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.audios >= 1 {
		return 0, spec.Errorf(contract.StatusResourceExhausted, "one audio stream")
	}
	caps := audioCapabilities()
	if !slices.Contains(caps.SupportedCodecs, args.AudioCodec) || !slices.Contains(caps.SupportedSampleRates, args.SampleRate) ||
		!slices.Contains(caps.SupportedBitDepths, args.BitDepth) {
		return 0, spec.Errorf(contract.StatusDynamicConstraintError, "audio capabilities")
	}
	m.audios++
	m.audioN++
	return uint16(m.audioN), nil //nolint:gosec // a test's counter
}

func (m *mockStreams) AudioStreamDeallocate(context.Context, uint16) error {
	m.mu.Lock()
	m.audios--
	m.mu.Unlock()
	return nil
}

func (m *mockStreams) SnapshotStreamAllocate(_ context.Context, args csdef.SnapshotStreamStruct) (uint16, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.snapshots >= 1 {
		return 0, spec.Errorf(contract.StatusResourceExhausted, "one snapshot stream")
	}
	if !slices.ContainsFunc(snapshotCapabilities(), func(c csdef.SnapshotCapabilitiesStruct) bool { return c.ImageCodec == args.ImageCodec }) {
		return 0, spec.Errorf(contract.StatusDynamicConstraintError, "image codec")
	}
	m.snapshots++
	m.snapshotN++
	return uint16(m.snapshotN), nil //nolint:gosec // a test's counter
}

func (m *mockStreams) SnapshotStreamModify(context.Context, uint16, *bool, *bool) error {
	m.mu.Lock()
	m.snapModified++
	m.mu.Unlock()
	return nil
}

func (m *mockStreams) SnapshotStreamDeallocate(context.Context, uint16) error {
	m.mu.Lock()
	m.snapshots--
	m.mu.Unlock()
	return nil
}

func (m *mockStreams) CaptureSnapshot(_ context.Context, _ *uint16, res csdef.VideoResolutionStruct) (csdef.CaptureSnapshotResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.captureErr != nil {
		return csdef.CaptureSnapshotResponse{}, m.captureErr
	}
	data := dummyJPEG
	if m.image != nil {
		data = m.image
	}
	return csdef.CaptureSnapshotResponse{Data: slices.Clone(data), ImageCodec: csdef.ImageCodecJpeg, Resolution: res}, nil
}

// chipAvStreamConfig is MakeInitArguments
// (TestCameraAVStreamManagementCluster.cpp:90-146).
func chipAvStreamConfig(m *mockStreams) camera.AvStreamConfig {
	return camera.AvStreamConfig{
		Version: versiontest.Profile(),
		Features: csdef.FeatureVideo | csdef.FeatureAudio | csdef.FeatureSnapshot | csdef.FeatureSpeaker |
			csdef.FeatureImageControl | csdef.FeaturePrivacy | csdef.FeatureWatermark | csdef.FeatureHighDynamicRange |
			csdef.FeatureNightVision,
		Attributes: []datatype.AttributeID{
			csdef.AttrHardPrivacyModeOn, csdef.AttrMicrophoneAgcEnabled, csdef.AttrImageRotation,
			csdef.AttrImageFlipHorizontal, csdef.AttrImageFlipVertical, csdef.AttrStatusLightEnabled, csdef.AttrStatusLightBrightness,
		},
		Initial: csdef.Patch{
			MaxConcurrentEncoders:            new(uint8(1)),
			MaxEncodedPixelRate:              new(uint32(248832000)),
			VideoSensorParams:                new(videoSensorParams()),
			NightVisionUsesInfrared:          new(false),
			MinViewportResolution:            new(csdef.VideoResolutionStruct{Width: 640, Height: 480}),
			RateDistortionTradeOffPoints:     new(rateDistortionTradeOffPoints()),
			MaxContentBufferSize:             new(uint32(4096)),
			MicrophoneCapabilities:           new(audioCapabilities()),
			SpeakerCapabilities:              new(audioCapabilities()),
			TwoWayTalkSupport:                new(csdef.TwoWayTalkSupportTypeFullDuplex),
			SnapshotCapabilities:             new(snapshotCapabilities()),
			MaxNetworkBandwidth:              new(uint32(128000000)),
			SupportedStreamUsages:            new(slices.Clone(supportedStreamUsages)),
			SoftRecordingPrivacyModeEnabled:  new(true),
			SoftLivestreamPrivacyModeEnabled: new(true),
			HardPrivacyModeOn:                new(true),
			NightVision:                      new(csdef.TriStateAutoAuto),
			Viewport:                         new(csdef.ViewportStruct{X1: 0, Y1: 0, X2: 1920, Y2: 1080}),
			SpeakerMuted:                     new(true),
			SpeakerVolumeLevel:               new(uint8(1)),
			SpeakerMinLevel:                  new(uint8(1)),
			SpeakerMaxLevel:                  new(uint8(254)),
			MicrophoneMuted:                  new(true),
			MicrophoneVolumeLevel:            new(uint8(1)),
			MicrophoneMinLevel:               new(uint8(1)),
			MicrophoneMaxLevel:               new(uint8(254)),
			MicrophoneAgcEnabled:             new(true),
			ImageRotation:                    new(uint16(0)),
			ImageFlipHorizontal:              new(false),
			ImageFlipVertical:                new(false),
			StatusLightEnabled:               new(true),
			StatusLightBrightness:            new(csdef.ThreeLevelAutoMedium),
		},
		Video: m, Audio: m, Snapshot: m, Capture: m,
	}
}

func newChipAvStream(t *testing.T, edit ...func(*camera.AvStreamConfig)) (*camera.AvStream, *mockStreams) {
	t.Helper()
	m := &mockStreams{}
	cfg := chipAvStreamConfig(m)
	for _, e := range edit {
		e(&cfg)
	}
	a, err := camera.NewAvStream(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a, m
}

// readStream reads an attribute as T.
func readStream[T any](t *testing.T, a *camera.AvStream, attrID datatype.AttributeID) T {
	t.Helper()
	v, ok := a.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
	if !ok {
		t.Fatalf("attribute 0x%04X not readable", attrID)
	}
	var got T
	if !spec.Assign(&got, v) {
		t.Fatalf("attribute 0x%04X is %T", attrID, v)
	}
	return got
}

// writeStream writes v as a controller's write arrives: an integer or
// enum as the uint64 the TLV decoder yields.
func writeStream(a *camera.AvStream, attrID datatype.AttributeID, v any) contract.Status {
	if rv := reflect.ValueOf(v); rv.CanUint() {
		v = rv.Uint()
	}
	return statusOf(func() error {
		_, err := a.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID, v)
		return err
	}())
}

func invokeStream(a *camera.AvStream, cmdID datatype.CommandID, req any) (any, contract.Status) {
	resp, err := a.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmdID, req)
	return resp, statusOf(err)
}

func wantCode(t *testing.T, what string, got, want contract.Status) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: status %s, want %s", what, got, want)
	}
}

func bptr(b bool) *bool { return &b }

func res(w, h uint16) csdef.VideoResolutionStruct {
	return csdef.VideoResolutionStruct{Width: w, Height: h}
}

// videoAllocate is the request the command cases share
// (TestCameraAVStreamManagementCluster.cpp:1117-1129).
func videoAllocate() csdef.VideoStreamAllocateRequest {
	return csdef.VideoStreamAllocateRequest{
		StreamUsage: csdef.StreamUsageLiveView, VideoCodec: csdef.VideoCodecH264,
		MinFrameRate: 30, MaxFrameRate: 120, MinResolution: res(640, 480), MaxResolution: res(1280, 720),
		MinBitRate: 10000, MaxBitRate: 10000, KeyFrameInterval: 4, WatermarkEnabled: bptr(false),
	}
}

// audioAllocate is the request the command cases share
// (TestCameraAVStreamManagementCluster.cpp:995-1003).
func audioAllocate() csdef.AudioStreamAllocateRequest {
	return csdef.AudioStreamAllocateRequest{
		StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus,
		ChannelCount: 2, SampleRate: 48000, BitRate: 128000, BitDepth: 24,
	}
}

// snapshotAllocate is the request the command cases share
// (TestCameraAVStreamManagementCluster.cpp:1296-1304).
func snapshotAllocate() csdef.SnapshotStreamAllocateRequest {
	return csdef.SnapshotStreamAllocateRequest{
		ImageCodec: csdef.ImageCodecJpeg, MaxFrameRate: 30, MinResolution: res(640, 480), MaxResolution: res(1280, 720),
		Quality: 80, WatermarkEnabled: bptr(false),
	}
}

func TestChipAvStreamAttributes(t *testing.T) { //nolint:funlen // one subtest per chip TEST_F
	t.Run("TestAttributes", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		want := []uint32{
			uint32(csdef.AttrMaxConcurrentEncoders), uint32(csdef.AttrMaxEncodedPixelRate), uint32(csdef.AttrVideoSensorParams),
			uint32(csdef.AttrNightVisionUsesInfrared), uint32(csdef.AttrMinViewportResolution), uint32(csdef.AttrRateDistortionTradeOffPoints),
			uint32(csdef.AttrMaxContentBufferSize), uint32(csdef.AttrMicrophoneCapabilities), uint32(csdef.AttrSpeakerCapabilities),
			uint32(csdef.AttrTwoWayTalkSupport), uint32(csdef.AttrSnapshotCapabilities), uint32(csdef.AttrMaxNetworkBandwidth),
			uint32(csdef.AttrCurrentFrameRate), uint32(csdef.AttrHdrModeEnabled), uint32(csdef.AttrSupportedStreamUsages),
			uint32(csdef.AttrAllocatedVideoStreams), uint32(csdef.AttrAllocatedAudioStreams), uint32(csdef.AttrAllocatedSnapshotStreams),
			uint32(csdef.AttrStreamUsagePriorities), uint32(csdef.AttrSoftRecordingPrivacyModeEnabled), uint32(csdef.AttrSoftLivestreamPrivacyModeEnabled),
			uint32(csdef.AttrHardPrivacyModeOn), uint32(csdef.AttrNightVision), uint32(csdef.AttrViewport), uint32(csdef.AttrSpeakerMuted),
			uint32(csdef.AttrSpeakerVolumeLevel), uint32(csdef.AttrSpeakerMaxLevel), uint32(csdef.AttrSpeakerMinLevel), uint32(csdef.AttrMicrophoneMuted),
			uint32(csdef.AttrMicrophoneVolumeLevel), uint32(csdef.AttrMicrophoneMaxLevel), uint32(csdef.AttrMicrophoneMinLevel),
			uint32(csdef.AttrMicrophoneAgcEnabled), uint32(csdef.AttrImageRotation), uint32(csdef.AttrImageFlipHorizontal),
			uint32(csdef.AttrImageFlipVertical), uint32(csdef.AttrStatusLightEnabled), uint32(csdef.AttrStatusLightBrightness),
		}
		var got []uint32
		for _, id := range a.MatterDescribe().Attributes {
			if id < 0xFFF0 {
				got = append(got, uint32(id))
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("attributes %v, want %v", got, want)
		}
	})
	t.Run("TestAcceptedCommands", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		want := []datatype.CommandID{
			csdef.CmdVideoStreamAllocate, csdef.CmdVideoStreamDeallocate, csdef.CmdVideoStreamModify,
			csdef.CmdAudioStreamAllocate, csdef.CmdAudioStreamDeallocate, csdef.CmdSnapshotStreamAllocate,
			csdef.CmdSnapshotStreamDeallocate, csdef.CmdSnapshotStreamModify, csdef.CmdSetStreamPriorities, csdef.CmdCaptureSnapshot,
		}
		got := slices.Clone(a.MatterDescribe().AcceptedCommands)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("accepted %v, want %v", got, want)
		}
	})
	t.Run("TestReadClusterRevisionAttribute", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		if got := readStream[uint16](t, a, 0xFFFD); got != csdef.Definition(versiontest.Profile()).Revision {
			t.Fatalf("ClusterRevision %d", got)
		}
	})
	reads := []struct {
		name  string
		line  string
		check func(t *testing.T, a *camera.AvStream)
	}{
		{"TestReadMaxConcurrentEncoders", ":431-436", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[uint8](t, a, csdef.AttrMaxConcurrentEncoders) != 1 {
				t.Fatal("MaxConcurrentEncoders")
			}
		}},
		{"TestReadMaxEncodedPixelRate", ":438-443", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[uint32](t, a, csdef.AttrMaxEncodedPixelRate) != 248832000 {
				t.Fatal("MaxEncodedPixelRate")
			}
		}},
		{"TestReadVideoSensorParams", ":445-454", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			p := readStream[csdef.VideoSensorParamsStruct](t, a, csdef.AttrVideoSensorParams)
			if p.SensorWidth != 1920 || p.SensorHeight != 1080 || p.MaxFps != 120 || p.MaxHdrfps == nil || *p.MaxHdrfps != 30 {
				t.Fatalf("VideoSensorParams %+v", p)
			}
		}},
		{"TestReadNightVisionUsesInfrared", ":456-461", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[bool](t, a, csdef.AttrNightVisionUsesInfrared) {
				t.Fatal("NightVisionUsesInfrared")
			}
		}},
		{"TestReadMinViewportResolution", ":463-469", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if r := readStream[csdef.VideoResolutionStruct](t, a, csdef.AttrMinViewportResolution); r != res(640, 480) {
				t.Fatalf("MinViewportResolution %+v", r)
			}
		}},
		{"TestReadRateDistortionTradeOffPoints", ":471-484", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if l := readStream[[]csdef.RateDistortionTradeOffPointsStruct](t, a, csdef.AttrRateDistortionTradeOffPoints); len(l) != 1 {
				t.Fatalf("RateDistortionTradeOffPoints %d", len(l))
			}
		}},
		{"TestReadMaxContentBufferSize", ":486-491", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[uint32](t, a, csdef.AttrMaxContentBufferSize) != 4096 {
				t.Fatal("MaxContentBufferSize")
			}
		}},
		{"TestReadMicrophoneCapabilities", ":493-508", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			c := readStream[csdef.AudioCapabilitiesStruct](t, a, csdef.AttrMicrophoneCapabilities)
			if c.MaxNumberOfChannels != 2 || len(c.SupportedCodecs) != 2 {
				t.Fatalf("MicrophoneCapabilities %+v", c)
			}
		}},
		{"TestReadSpeakerCapabilities", ":510-525", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			c := readStream[csdef.AudioCapabilitiesStruct](t, a, csdef.AttrSpeakerCapabilities)
			if c.MaxNumberOfChannels != 2 || len(c.SupportedCodecs) != 2 {
				t.Fatalf("SpeakerCapabilities %+v", c)
			}
		}},
		{"TestReadTwoWayTalkSupport", ":527-532", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[csdef.TwoWayTalkSupportTypeEnum](t, a, csdef.AttrTwoWayTalkSupport) != csdef.TwoWayTalkSupportTypeFullDuplex {
				t.Fatal("TwoWayTalkSupport")
			}
		}},
		{"TestReadSnapshotCapabilities", ":534-546", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if l := readStream[[]csdef.SnapshotCapabilitiesStruct](t, a, csdef.AttrSnapshotCapabilities); len(l) != 2 {
				t.Fatalf("SnapshotCapabilities %d", len(l))
			}
		}},
		{"TestReadMaxNetworkBandwidth", ":548-553", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[uint32](t, a, csdef.AttrMaxNetworkBandwidth) != 128000000 {
				t.Fatal("MaxNetworkBandwidth")
			}
		}},
		{"TestReadCurrentFrameRate", ":555-560", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[uint16](t, a, csdef.AttrCurrentFrameRate) != 0 {
				t.Fatal("CurrentFrameRate")
			}
		}},
		{"TestReadSupportedStreamUsages", ":577-589", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if l := readStream[[]csdef.StreamUsageEnum](t, a, csdef.AttrSupportedStreamUsages); len(l) != 2 {
				t.Fatalf("SupportedStreamUsages %v", l)
			}
		}},
		{"TestReadAllocatedVideoStreams", ":591-603", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if l := readStream[[]csdef.VideoStreamStruct](t, a, csdef.AttrAllocatedVideoStreams); len(l) != 0 {
				t.Fatalf("AllocatedVideoStreams %v", l)
			}
		}},
		{"TestReadAllocatedAudioStreams", ":605-617", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if l := readStream[[]csdef.AudioStreamStruct](t, a, csdef.AttrAllocatedAudioStreams); len(l) != 0 {
				t.Fatalf("AllocatedAudioStreams %v", l)
			}
		}},
		{"TestReadAllocatedSnapshotStreams", ":619-631", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if l := readStream[[]csdef.SnapshotStreamStruct](t, a, csdef.AttrAllocatedSnapshotStreams); len(l) != 0 {
				t.Fatalf("AllocatedSnapshotStreams %v", l)
			}
		}},
		{"TestReadStreamUsagePriorities", ":633-645", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if l := readStream[[]csdef.StreamUsageEnum](t, a, csdef.AttrStreamUsagePriorities); len(l) != 2 {
				t.Fatalf("StreamUsagePriorities %v", l)
			}
		}},
		{"TestReadHardPrivacyModeOn", ":683-688", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if !readStream[bool](t, a, csdef.AttrHardPrivacyModeOn) {
				t.Fatal("HardPrivacyModeOn")
			}
		}},
		{"TestReadSpeakerMaxLevel", ":794-799", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[uint8](t, a, csdef.AttrSpeakerMaxLevel) != 254 {
				t.Fatal("SpeakerMaxLevel")
			}
		}},
		{"TestReadSpeakerMinLevel", ":801-806", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[uint8](t, a, csdef.AttrSpeakerMinLevel) != 1 {
				t.Fatal("SpeakerMinLevel")
			}
		}},
		{"TestReadMicrophoneMaxLevel", ":855-860", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[uint8](t, a, csdef.AttrMicrophoneMaxLevel) != 254 {
				t.Fatal("MicrophoneMaxLevel")
			}
		}},
		{"TestReadMicrophoneMinLevel", ":862-867", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if readStream[uint8](t, a, csdef.AttrMicrophoneMinLevel) != 1 {
				t.Fatal("MicrophoneMinLevel")
			}
		}},
		{"TestReadMicrophoneAGCEnabled", ":869-874", func(t *testing.T, a *camera.AvStream) {
			t.Helper()
			if !readStream[bool](t, a, csdef.AttrMicrophoneAgcEnabled) {
				t.Fatal("MicrophoneAgcEnabled")
			}
		}},
	}
	for _, r := range reads {
		t.Run(r.name+" "+r.line, func(t *testing.T) {
			a, _ := newChipAvStream(t)
			r.check(t, a)
		})
	}
}

// TestChipAvStreamReadWrite holds the chip cases that read a value, write
// others and read them back; the viewport, volume level and rotation cases
// also write values that are refused with CONSTRAINT_ERROR.
func TestChipAvStreamReadWrite(t *testing.T) {
	cases := []struct {
		name    string // chip TEST_F
		attrID  datatype.AttributeID
		initial any
		writes  []any
	}{
		{"TestReadWriteHDRModeEnabled", csdef.AttrHdrModeEnabled, false, []any{true, false}},
		{"TestReadWriteSoftRecordingPrivacyModeEnabled", csdef.AttrSoftRecordingPrivacyModeEnabled, true, []any{false, true}},
		{"TestReadWriteSoftLivestreamPrivacyModeEnabled", csdef.AttrSoftLivestreamPrivacyModeEnabled, true, []any{false, true}},
		{"TestReadWriteNightVision", csdef.AttrNightVision, csdef.TriStateAutoAuto, []any{csdef.TriStateAutoOn, csdef.TriStateAutoOff}},
		{"TestReadWriteSpeakerMuted", csdef.AttrSpeakerMuted, true, []any{false, true}},
		{"TestReadWriteMicrophoneMuted", csdef.AttrMicrophoneMuted, true, []any{false, true}},
		{"TestReadWriteImageFlipHorizontal", csdef.AttrImageFlipHorizontal, false, []any{true, false}},
		{"TestReadWriteImageFlipVertical", csdef.AttrImageFlipVertical, false, []any{true, false}},
		{"TestReadWriteStatusLightEnabled", csdef.AttrStatusLightEnabled, true, []any{false, true}},
		{
			"TestReadWriteStatusLightBrightness", csdef.AttrStatusLightBrightness, csdef.ThreeLevelAutoMedium,
			[]any{csdef.ThreeLevelAutoLow, csdef.ThreeLevelAutoHigh, csdef.ThreeLevelAutoAuto, csdef.ThreeLevelAutoMedium},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, _ := newChipAvStream(t)
			same := func(want any) bool {
				got, ok := a.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), c.attrID)
				if !ok {
					return false
				}
				v, ok := spec.Convert(got, reflect.TypeOf(want))
				return ok && v.Interface() == want
			}
			if !same(c.initial) {
				t.Fatalf("initial, want %v", c.initial)
			}
			for _, w := range c.writes {
				wantCode(t, "write", writeStream(a, c.attrID, w), contract.StatusSuccess)
				if !same(w) {
					t.Fatalf("after writing %v", w)
				}
			}
		})
	}
	t.Run("TestReadWriteViewport", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		full := csdef.ViewportStruct{X2: 1920, Y2: 1080}
		if vp := readStream[csdef.ViewportStruct](t, a, csdef.AttrViewport); vp != full {
			t.Fatalf("Viewport %+v", vp)
		}
		wantCode(t, "too small", writeStream(a, csdef.AttrViewport, csdef.ViewportStruct{X1: 10, Y1: 20, X2: 640, Y2: 480}), contract.StatusConstraintError)
		if vp := readStream[csdef.ViewportStruct](t, a, csdef.AttrViewport); vp != full {
			t.Fatalf("Viewport changed to %+v", vp)
		}
		for _, vp := range []csdef.ViewportStruct{{X2: 1280, Y2: 720}, full} {
			wantCode(t, "valid", writeStream(a, csdef.AttrViewport, vp), contract.StatusSuccess)
			if got := readStream[csdef.ViewportStruct](t, a, csdef.AttrViewport); got != vp {
				t.Fatalf("Viewport %+v, want %+v", got, vp)
			}
		}
	})
	levels := []struct {
		name              string
		level, minA, maxA uint32
		write, readBack   uint8
		outOfRange        []uint8
	}{
		{"TestReadWriteSpeakerVolumeLevel", uint32(csdef.AttrSpeakerVolumeLevel), uint32(csdef.AttrSpeakerMinLevel), uint32(csdef.AttrSpeakerMaxLevel), 100, 100, []uint8{0, 255}},
		{"TestReadWriteMicrophoneVolumeLevel", uint32(csdef.AttrMicrophoneVolumeLevel), uint32(csdef.AttrMicrophoneMinLevel), uint32(csdef.AttrMicrophoneMaxLevel), 50, 50, []uint8{0, 255}},
	}
	for _, l := range levels {
		t.Run(l.name, func(t *testing.T) {
			a, _ := newChipAvStream(t)
			if readStream[uint8](t, a, datatype.AttributeID(l.level)) != 1 {
				t.Fatal("initial level")
			}
			wantCode(t, "write", writeStream(a, datatype.AttributeID(l.level), l.write), contract.StatusSuccess)
			if readStream[uint8](t, a, datatype.AttributeID(l.level)) != l.readBack {
				t.Fatal("read back")
			}
			for _, bound := range []uint32{l.minA, l.maxA} {
				b := readStream[uint8](t, a, datatype.AttributeID(bound))
				wantCode(t, "bound", writeStream(a, datatype.AttributeID(l.level), b), contract.StatusSuccess)
				if readStream[uint8](t, a, datatype.AttributeID(l.level)) != b {
					t.Fatalf("level at bound %d", b)
				}
			}
			for _, v := range l.outOfRange {
				wantCode(t, "out of range", writeStream(a, datatype.AttributeID(l.level), v), contract.StatusConstraintError)
			}
			wantCode(t, "restore", writeStream(a, datatype.AttributeID(l.level), uint8(1)), contract.StatusSuccess)
		})
	}
	t.Run("TestReadWriteImageRotation", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		if readStream[uint16](t, a, csdef.AttrImageRotation) != 0 {
			t.Fatal("initial rotation")
		}
		for _, r := range []uint16{90, 180, 270} {
			wantCode(t, "rotate", writeStream(a, csdef.AttrImageRotation, r), contract.StatusSuccess)
			if readStream[uint16](t, a, csdef.AttrImageRotation) != r {
				t.Fatalf("rotation %d", r)
			}
		}
		wantCode(t, "360", writeStream(a, csdef.AttrImageRotation, uint16(360)), contract.StatusConstraintError)
		wantCode(t, "restore", writeStream(a, csdef.AttrImageRotation, uint16(0)), contract.StatusSuccess)
	})
}

func TestChipAvStreamCommands(t *testing.T) { //nolint:gocognit,funlen,maintidx // one subtest per chip TEST_F
	t.Run("TestAudioStreamAllocateCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		resp, st := invokeStream(a, csdef.CmdAudioStreamAllocate, audioAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		if r, _ := resp.(csdef.AudioStreamAllocateResponse); r.AudioStreamId != 1 {
			t.Fatalf("response %+v", resp)
		}
		for _, c := range []struct {
			what string
			edit func(*csdef.AudioStreamAllocateRequest)
			want contract.Status
		}{
			{"channelCount 0", func(r *csdef.AudioStreamAllocateRequest) { r.ChannelCount = 0 }, contract.StatusConstraintError},
			{"channelCount 9", func(r *csdef.AudioStreamAllocateRequest) { r.ChannelCount = 9 }, contract.StatusConstraintError},
			{"sampleRate 0", func(r *csdef.AudioStreamAllocateRequest) { r.SampleRate = 0 }, contract.StatusConstraintError},
			{"bitRate 0", func(r *csdef.AudioStreamAllocateRequest) { r.BitRate = 0 }, contract.StatusConstraintError},
			{"bitDepth 12", func(r *csdef.AudioStreamAllocateRequest) { r.BitDepth = 12 }, contract.StatusConstraintError},
			{"Analysis not prioritised", func(r *csdef.AudioStreamAllocateRequest) { r.StreamUsage = csdef.StreamUsageAnalysis }, contract.StatusInvalidInState},
			{"second stream", func(*csdef.AudioStreamAllocateRequest) {}, contract.StatusResourceExhausted},
		} {
			req := audioAllocate()
			c.edit(&req)
			_, st := invokeStream(a, csdef.CmdAudioStreamAllocate, req)
			wantCode(t, c.what, st, c.want)
		}
	})
	t.Run("TestAudioStreamAllocateCommandUnsupportedBitDepth", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		req := audioAllocate()
		req.BitDepth = 8
		_, st := invokeStream(a, csdef.CmdAudioStreamAllocate, req)
		wantCode(t, "bitDepth 8", st, contract.StatusDynamicConstraintError)
	})
	t.Run("TestAudioStreamDeallocateCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		resp, st := invokeStream(a, csdef.CmdAudioStreamAllocate, audioAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		id := resp.(csdef.AudioStreamAllocateResponse).AudioStreamId
		if len(a.AudioStreams()) != 1 {
			t.Fatal("one stream")
		}
		_, st = invokeStream(a, csdef.CmdAudioStreamDeallocate, csdef.AudioStreamDeallocateRequest{AudioStreamId: id})
		wantCode(t, "deallocate", st, contract.StatusSuccess)
		if len(a.AudioStreams()) != 0 {
			t.Fatal("no stream")
		}
		for _, id := range []uint16{id, 999} {
			_, st = invokeStream(a, csdef.CmdAudioStreamDeallocate, csdef.AudioStreamDeallocateRequest{AudioStreamId: id})
			wantCode(t, "unknown", st, contract.StatusNotFound)
		}
	})
	t.Run("TestVideoStreamAllocateCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		req := videoAllocate()
		req.MaxFrameRate = videoSensorParams().MaxFps
		resp, st := invokeStream(a, csdef.CmdVideoStreamAllocate, req)
		wantCode(t, "allocate", st, contract.StatusSuccess)
		if r, _ := resp.(csdef.VideoStreamAllocateResponse); r.VideoStreamId != 1 || len(a.VideoStreams()) != 1 {
			t.Fatalf("response %+v, streams %d", resp, len(a.VideoStreams()))
		}
		for _, c := range []struct {
			what string
			edit func(*csdef.VideoStreamAllocateRequest)
			want contract.Status
		}{
			{"Analysis not prioritised", func(r *csdef.VideoStreamAllocateRequest) { r.StreamUsage = csdef.StreamUsageAnalysis }, contract.StatusInvalidInState},
			{"minFrameRate 121", func(r *csdef.VideoStreamAllocateRequest) { r.MinFrameRate = 121 }, contract.StatusConstraintError},
			{"minResolution 1281x720", func(r *csdef.VideoStreamAllocateRequest) { r.MinResolution = res(1281, 720) }, contract.StatusConstraintError},
			{"minBitRate 10001", func(r *csdef.VideoStreamAllocateRequest) { r.MinBitRate = 10001 }, contract.StatusConstraintError},
			{"keyFrameInterval 65501", func(r *csdef.VideoStreamAllocateRequest) { r.KeyFrameInterval = 65501 }, contract.StatusConstraintError},
			{"HEVC", func(r *csdef.VideoStreamAllocateRequest) { r.VideoCodec = csdef.VideoCodecHevc }, contract.StatusDynamicConstraintError},
			{"second stream", func(*csdef.VideoStreamAllocateRequest) {}, contract.StatusResourceExhausted},
		} {
			r := req
			c.edit(&r)
			_, st := invokeStream(a, csdef.CmdVideoStreamAllocate, r)
			wantCode(t, c.what, st, c.want)
		}
	})
	t.Run("TestVideoStreamDeallocateCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		resp, st := invokeStream(a, csdef.CmdVideoStreamAllocate, videoAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		id := resp.(csdef.VideoStreamAllocateResponse).VideoStreamId
		_, st = invokeStream(a, csdef.CmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: id})
		wantCode(t, "deallocate", st, contract.StatusSuccess)
		if len(a.VideoStreams()) != 0 {
			t.Fatal("no stream")
		}
		for _, id := range []uint16{id, 999} {
			_, st = invokeStream(a, csdef.CmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: id})
			wantCode(t, "unknown", st, contract.StatusNotFound)
		}
	})
	t.Run("TestVideoStreamModifyCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		resp, st := invokeStream(a, csdef.CmdVideoStreamAllocate, videoAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		id := resp.(csdef.VideoStreamAllocateResponse).VideoStreamId
		for _, wm := range []bool{true, false} {
			_, st = invokeStream(a, csdef.CmdVideoStreamModify, csdef.VideoStreamModifyRequest{VideoStreamId: id, WatermarkEnabled: bptr(wm)})
			wantCode(t, "modify", st, contract.StatusSuccess)
			l := readStream[[]csdef.VideoStreamStruct](t, a, csdef.AttrAllocatedVideoStreams)
			if len(l) != 1 || l[0].VideoStreamId != id || l[0].WatermarkEnabled == nil || *l[0].WatermarkEnabled != wm {
				t.Fatalf("streams %+v", l)
			}
		}
		_, st = invokeStream(a, csdef.CmdVideoStreamModify, csdef.VideoStreamModifyRequest{VideoStreamId: 999, WatermarkEnabled: bptr(false)})
		wantCode(t, "unknown", st, contract.StatusNotFound)
	})
	t.Run("TestSnapshotStreamAllocateCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		resp, st := invokeStream(a, csdef.CmdSnapshotStreamAllocate, snapshotAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		if r, _ := resp.(csdef.SnapshotStreamAllocateResponse); r.SnapshotStreamId != 1 || len(a.SnapshotStreams()) != 1 {
			t.Fatalf("response %+v", resp)
		}
		for _, c := range []struct {
			what string
			edit func(*csdef.SnapshotStreamAllocateRequest)
			want contract.Status
		}{
			{"maxFrameRate 0", func(r *csdef.SnapshotStreamAllocateRequest) { r.MaxFrameRate = 0 }, contract.StatusConstraintError},
			{"minResolution 1281x720", func(r *csdef.SnapshotStreamAllocateRequest) { r.MinResolution = res(1281, 720) }, contract.StatusConstraintError},
			{"quality 0", func(r *csdef.SnapshotStreamAllocateRequest) { r.Quality = 0 }, contract.StatusConstraintError},
			{"quality 101", func(r *csdef.SnapshotStreamAllocateRequest) { r.Quality = 101 }, contract.StatusConstraintError},
			{"maxFrameRate 200", func(r *csdef.SnapshotStreamAllocateRequest) { r.MaxFrameRate = 200 }, contract.StatusDynamicConstraintError},
			{"second stream", func(*csdef.SnapshotStreamAllocateRequest) {}, contract.StatusResourceExhausted},
		} {
			r := snapshotAllocate()
			c.edit(&r)
			_, st := invokeStream(a, csdef.CmdSnapshotStreamAllocate, r)
			wantCode(t, c.what, st, c.want)
		}
	})
	t.Run("TestSnapshotStreamDeallocateCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		req := snapshotAllocate()
		req.MaxResolution = res(640, 480)
		resp, st := invokeStream(a, csdef.CmdSnapshotStreamAllocate, req)
		wantCode(t, "allocate", st, contract.StatusSuccess)
		id := resp.(csdef.SnapshotStreamAllocateResponse).SnapshotStreamId
		_, st = invokeStream(a, csdef.CmdSnapshotStreamDeallocate, csdef.SnapshotStreamDeallocateRequest{SnapshotStreamId: id})
		wantCode(t, "deallocate", st, contract.StatusSuccess)
		if len(a.SnapshotStreams()) != 0 {
			t.Fatal("no stream")
		}
		for _, id := range []uint16{id, 999} {
			_, st = invokeStream(a, csdef.CmdSnapshotStreamDeallocate, csdef.SnapshotStreamDeallocateRequest{SnapshotStreamId: id})
			wantCode(t, "unknown", st, contract.StatusNotFound)
		}
	})
	t.Run("TestSnapshotStreamModifyCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		req := snapshotAllocate()
		req.MinResolution, req.MaxResolution = res(1280, 720), res(1280, 720)
		resp, st := invokeStream(a, csdef.CmdSnapshotStreamAllocate, req)
		wantCode(t, "allocate", st, contract.StatusSuccess)
		id := resp.(csdef.SnapshotStreamAllocateResponse).SnapshotStreamId
		for _, wm := range []bool{true, false} {
			_, st = invokeStream(a, csdef.CmdSnapshotStreamModify, csdef.SnapshotStreamModifyRequest{SnapshotStreamId: id, WatermarkEnabled: bptr(wm)})
			wantCode(t, "modify", st, contract.StatusSuccess)
			l := readStream[[]csdef.SnapshotStreamStruct](t, a, csdef.AttrAllocatedSnapshotStreams)
			if len(l) != 1 || l[0].SnapshotStreamId != id || l[0].WatermarkEnabled == nil || *l[0].WatermarkEnabled != wm {
				t.Fatalf("streams %+v", l)
			}
		}
		_, st = invokeStream(a, csdef.CmdSnapshotStreamModify, csdef.SnapshotStreamModifyRequest{SnapshotStreamId: 999, WatermarkEnabled: bptr(false)})
		wantCode(t, "unknown", st, contract.StatusNotFound)
	})
	t.Run("TestSetStreamPrioritiesCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		set := func(p ...csdef.StreamUsageEnum) contract.Status {
			_, st := invokeStream(a, csdef.CmdSetStreamPriorities, csdef.SetStreamPrioritiesRequest{StreamPriorities: p})
			return st
		}
		wantCode(t, "Recording, LiveView", set(csdef.StreamUsageRecording, csdef.StreamUsageLiveView), contract.StatusSuccess)
		if l := readStream[[]csdef.StreamUsageEnum](t, a, csdef.AttrStreamUsagePriorities); !slices.Equal(l, []csdef.StreamUsageEnum{csdef.StreamUsageRecording, csdef.StreamUsageLiveView}) {
			t.Fatalf("priorities %v", l)
		}
		wantCode(t, "unknown 0xFF", set(0xFF), contract.StatusInvalidCommand)
		wantCode(t, "repeated", set(csdef.StreamUsageLiveView, csdef.StreamUsageLiveView), contract.StatusAlreadyExists)
		wantCode(t, "Analysis unsupported", set(csdef.StreamUsageAnalysis), contract.StatusDynamicConstraintError)
		_, st := invokeStream(a, csdef.CmdVideoStreamAllocate, videoAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		wantCode(t, "with a stream", set(csdef.StreamUsageLiveView), contract.StatusInvalidInState)
		// The allocated-streams check comes before the unknown usage
		// (CameraAVStreamManagementCluster.cpp:2689-2690, :2695-2698 at
		// 043d5633).
		wantCode(t, "with a stream, unknown 0xFF", set(0xFF), contract.StatusInvalidInState)
		_, st = invokeStream(a, csdef.CmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: 1})
		wantCode(t, "deallocate", st, contract.StatusSuccess)
		if len(a.VideoStreams()) != 0 {
			t.Fatal("no stream")
		}
	})
	t.Run("TestCaptureSnapshotCommand", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		resp, st := invokeStream(a, csdef.CmdSnapshotStreamAllocate, snapshotAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		id := resp.(csdef.SnapshotStreamAllocateResponse).SnapshotStreamId
		privacy := func(on bool) {
			t.Helper()
			if err := a.SetAttributes(context.Background(), specbase.Values{csdef.AttrSoftLivestreamPrivacyModeEnabled: on, csdef.AttrHardPrivacyModeOn: on}); err != nil {
				t.Fatal(err)
			}
		}
		privacy(false)
		req := csdef.CaptureSnapshotRequest{SnapshotStreamId: spec.Nullable[uint16]{Value: id}, RequestedResolution: res(640, 480)}
		resp, st = invokeStream(a, csdef.CmdCaptureSnapshot, req)
		wantCode(t, "capture", st, contract.StatusSuccess)
		img, _ := resp.(csdef.CaptureSnapshotResponse)
		if img.ImageCodec != csdef.ImageCodecJpeg || img.Resolution != res(640, 480) || len(img.Data) < 2 || img.Data[0] != 0xFF || img.Data[1] != 0xD8 {
			t.Fatalf("image %+v", img)
		}
		privacy(true)
		_, st = invokeStream(a, csdef.CmdCaptureSnapshot, req)
		wantCode(t, "privacy", st, contract.StatusInvalidInState)
		req.SnapshotStreamId.Value = 999
		_, st = invokeStream(a, csdef.CmdCaptureSnapshot, req)
		wantCode(t, "unknown stream", st, contract.StatusNotFound)
	})
	t.Run("TestCaptureSnapshotCommand_NoStreamAllocated", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		if err := a.SetAttributes(context.Background(), specbase.Values{csdef.AttrSoftLivestreamPrivacyModeEnabled: false, csdef.AttrHardPrivacyModeOn: false}); err != nil {
			t.Fatal(err)
		}
		_, st := invokeStream(a, csdef.CmdCaptureSnapshot, csdef.CaptureSnapshotRequest{SnapshotStreamId: spec.NullOf[uint16](), RequestedResolution: res(640, 480)})
		wantCode(t, "no stream", st, contract.StatusNotFound)
	})
}

func TestChipAvStreamRefCounts(t *testing.T) { //nolint:funlen // one subtest per chip TEST_F
	refCase := func(t *testing.T, allocate func(a *camera.AvStream) uint16, count func(a *camera.AvStream) uint8,
		kind csdef.StreamKind, underflow bool,
	) {
		t.Helper()
		a, _ := newChipAvStream(t)
		id := allocate(a)
		initial := count(a)
		if err := a.AcquireStream(context.Background(), kind, id); err != nil {
			t.Fatal(err)
		}
		if count(a) != initial+1 {
			t.Fatalf("count %d after increment", count(a))
		}
		if err := a.ReleaseStream(context.Background(), kind, id); err != nil {
			t.Fatal(err)
		}
		if count(a) != initial {
			t.Fatalf("count %d after decrement", count(a))
		}
		if err := a.AcquireStream(context.Background(), kind, 999); err != camera.ErrStreamNotFound { //nolint:errorlint // the sentinel as is
			t.Fatalf("unknown stream: %v", err)
		}
		if underflow {
			if err := a.ReleaseStream(context.Background(), kind, id); err != camera.ErrStreamRefCount { //nolint:errorlint // the sentinel as is
				t.Fatalf("below 0: %v", err)
			}
		}
	}
	t.Run("TestUpdateVideoStreamRefCount", func(t *testing.T) {
		refCase(t, func(a *camera.AvStream) uint16 {
			resp, _ := invokeStream(a, csdef.CmdVideoStreamAllocate, videoAllocate())
			return resp.(csdef.VideoStreamAllocateResponse).VideoStreamId
		}, func(a *camera.AvStream) uint8 {
			return readStream[[]csdef.VideoStreamStruct](t, a, csdef.AttrAllocatedVideoStreams)[0].ReferenceCount
		}, csdef.StreamKindVideo, true)
	})
	t.Run("TestUpdateAudioStreamRefCount", func(t *testing.T) {
		refCase(t, func(a *camera.AvStream) uint16 {
			resp, _ := invokeStream(a, csdef.CmdAudioStreamAllocate, audioAllocate())
			return resp.(csdef.AudioStreamAllocateResponse).AudioStreamId
		}, func(a *camera.AvStream) uint8 {
			return readStream[[]csdef.AudioStreamStruct](t, a, csdef.AttrAllocatedAudioStreams)[0].ReferenceCount
		}, csdef.StreamKindAudio, false)
	})
	t.Run("TestUpdateSnapshotStreamRefCount", func(t *testing.T) {
		refCase(t, func(a *camera.AvStream) uint16 {
			resp, _ := invokeStream(a, csdef.CmdSnapshotStreamAllocate, snapshotAllocate())
			return resp.(csdef.SnapshotStreamAllocateResponse).SnapshotStreamId
		}, func(a *camera.AvStream) uint8 {
			return readStream[[]csdef.SnapshotStreamStruct](t, a, csdef.AttrAllocatedSnapshotStreams)[0].ReferenceCount
		}, csdef.StreamKindSnapshot, false)
	})
	t.Run("TestReferenceCountResetOnBoot", func(t *testing.T) {
		a, _ := newChipAvStream(t, func(cfg *camera.AvStreamConfig) {
			cfg.AllocatedVideoStreams = []csdef.VideoStreamStruct{{
				VideoStreamId: 1, StreamUsage: csdef.StreamUsageLiveView, VideoCodec: csdef.VideoCodecH264,
				MinFrameRate: 30, MaxFrameRate: 120, MinResolution: res(640, 480), MaxResolution: res(1280, 720),
				MinBitRate: 10000, MaxBitRate: 10000, KeyFrameInterval: 4, WatermarkEnabled: bptr(false), ReferenceCount: 5,
			}}
		})
		l := readStream[[]csdef.VideoStreamStruct](t, a, csdef.AttrAllocatedVideoStreams)
		if len(l) != 1 || l[0].ReferenceCount != 0 {
			t.Fatalf("streams %+v", l)
		}
	})
}
