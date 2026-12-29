// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// CameraAvStreamManagement rules beside avstream_chip_test.go, each against
// the function of CameraAVStreamManagementCluster.cpp it holds.
package camera_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAvStreamConfigRules holds chip's ValidateConfiguration
// (CameraAVStreamManagementCluster.cpp:103-220 at 043d5633).
func TestAvStreamConfigRules(t *testing.T) {
	m := &mockStreams{}
	base := camera.AvStreamConfig{Version: versiontest.Profile(), Video: m, Audio: m, Snapshot: m, Capture: m}
	cases := []struct {
		name string
		edit func(*camera.AvStreamConfig)
		want error
	}{
		{"none of VDO ADO SNP", func(c *camera.AvStreamConfig) { c.Features = csdef.FeaturePrivacy }, camera.ErrAvStreamConfig},
		{"WMARK without VDO or SNP", func(c *camera.AvStreamConfig) { c.Features = csdef.FeatureAudio | csdef.FeatureWatermark }, camera.ErrAvStreamConfig},
		{"SPKR without ADO", func(c *camera.AvStreamConfig) { c.Features = csdef.FeatureVideo | csdef.FeatureSpeaker }, camera.ErrAvStreamConfig},
		{"NightVisionIllum without NV", func(c *camera.AvStreamConfig) {
			c.Features, c.Attributes = csdef.FeatureVideo, []datatype.AttributeID{csdef.AttrNightVisionIllum}
		}, camera.ErrAvStreamConfig},
		{"MicrophoneAgcEnabled without ADO", func(c *camera.AvStreamConfig) {
			c.Features, c.Attributes = csdef.FeatureVideo, []datatype.AttributeID{csdef.AttrMicrophoneAgcEnabled}
		}, camera.ErrAvStreamConfig},
		{"an image flip without ICTL", func(c *camera.AvStreamConfig) {
			c.Features, c.Attributes = csdef.FeatureVideo, []datatype.AttributeID{csdef.AttrImageFlipVertical}
		}, camera.ErrAvStreamConfig},
		{"ICTL without an image attribute", func(c *camera.AvStreamConfig) {
			c.Features = csdef.FeatureVideo | csdef.FeatureImageControl
		}, camera.ErrAvStreamConfig},
		{"an attribute chip does not take", func(c *camera.AvStreamConfig) {
			c.Features, c.Attributes = csdef.FeatureVideo, []datatype.AttributeID{csdef.AttrImageRotationDiscreteAngles}
		}, camera.ErrAvStreamConfig},
		{"VDO without a Viewport", func(c *camera.AvStreamConfig) { c.Features, c.Initial = csdef.FeatureVideo, csdef.Patch{} }, camera.ErrAvStreamConfig},
		{"a speaker volume below the minimum", func(c *camera.AvStreamConfig) {
			c.Features, c.Initial = csdef.FeatureAudio|csdef.FeatureSpeaker, csdef.Patch{SpeakerMinLevel: new(uint8(10)), SpeakerVolumeLevel: new(uint8(5))}
		}, camera.ErrAvStreamConfig},
		{"a microphone volume above the maximum", func(c *camera.AvStreamConfig) {
			c.Features, c.Initial = csdef.FeatureAudio, csdef.Patch{MicrophoneMaxLevel: new(uint8(50)), MicrophoneVolumeLevel: new(uint8(60))}
		}, camera.ErrAvStreamConfig},
		{"VDO without its port", func(c *camera.AvStreamConfig) { c.Features, c.Video = csdef.FeatureVideo, nil }, camera.ErrNoStreamPort},
		{"SNP without the capture", func(c *camera.AvStreamConfig) { c.Features, c.Capture = csdef.FeatureSnapshot, nil }, camera.ErrNoStreamPort},
	}
	for _, c := range cases {
		cfg := base
		c.edit(&cfg)
		if _, err := camera.NewAvStream(cfg); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	// A persisted stream the definition refuses fails the construction.
	cfg := base
	cfg.Features = csdef.FeatureAudio
	cfg.AllocatedAudioStreams = []csdef.AudioStreamStruct{{AudioStreamId: 1, ChannelCount: 0, SampleRate: 1, BitRate: 1, BitDepth: 8}}
	if _, err := camera.NewAvStream(cfg); !errors.Is(err, camera.ErrAvStreamConfig) {
		t.Errorf("a stream of 0 channels: %v", err)
	}
}

// TestAvStreamCommandRules holds chip's command handlers
// (CameraAVStreamManagementCluster.cpp:2178-2781 at 043d5633) and the
// narrowing of a reused stream (:383-421, :494-527).
func TestAvStreamCommandRules(t *testing.T) { //nolint:funlen // one rule per block
	t.Run("the request's optional fields follow WMARK and OSD", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		req := videoAllocate()
		req.WatermarkEnabled = nil
		_, st := invokeStream(a, csdef.CmdVideoStreamAllocate, req)
		wantCode(t, "no WatermarkEnabled with WMARK", st, contract.StatusInvalidCommand)
		req = videoAllocate()
		req.OsdEnabled = bptr(true)
		_, st = invokeStream(a, csdef.CmdVideoStreamAllocate, req)
		wantCode(t, "OSDEnabled without OSD", st, contract.StatusInvalidCommand)
		_, st = invokeStream(a, csdef.CmdVideoStreamAllocate, videoAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		_, st = invokeStream(a, csdef.CmdVideoStreamModify, csdef.VideoStreamModifyRequest{VideoStreamId: 1, OsdEnabled: bptr(true)})
		wantCode(t, "modify OSD without OSD", st, contract.StatusInvalidCommand)
		_, st = invokeStream(a, csdef.CmdVideoStreamModify, csdef.VideoStreamModifyRequest{VideoStreamId: 1})
		wantCode(t, "modify nothing", st, contract.StatusInvalidCommand)
		_, st = invokeStream(a, csdef.CmdSnapshotStreamModify, csdef.SnapshotStreamModifyRequest{SnapshotStreamId: 1})
		wantCode(t, "snapshot modify nothing", st, contract.StatusInvalidCommand)
	})
	t.Run("the request's constraints", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		for _, c := range []struct {
			what string
			cmd  datatype.CommandID
			req  any
		}{
			{"video Internal", csdef.CmdVideoStreamAllocate, func() any { r := videoAllocate(); r.StreamUsage = csdef.StreamUsageInternal; return r }()},
			{"video codec 9", csdef.CmdVideoStreamAllocate, func() any { r := videoAllocate(); r.VideoCodec = 9; return r }()},
			{"video max resolution 0", csdef.CmdVideoStreamAllocate, func() any { r := videoAllocate(); r.MaxResolution = res(0, 720); return r }()},
			{"audio Internal", csdef.CmdAudioStreamAllocate, func() any { r := audioAllocate(); r.StreamUsage = csdef.StreamUsageInternal; return r }()},
			{"audio codec 9", csdef.CmdAudioStreamAllocate, func() any { r := audioAllocate(); r.AudioCodec = 9; return r }()},
			{"image codec 9", csdef.CmdSnapshotStreamAllocate, func() any { r := snapshotAllocate(); r.ImageCodec = 9; return r }()},
			{"snapshot min resolution 0", csdef.CmdSnapshotStreamAllocate, func() any { r := snapshotAllocate(); r.MinResolution = res(640, 0); return r }()},
		} {
			_, st := invokeStream(a, c.cmd, c.req)
			wantCode(t, c.what, st, contract.StatusConstraintError)
		}
		_, st := invokeStream(a, csdef.CmdCaptureSnapshot, struct{}{})
		wantCode(t, "a foreign payload", st, contract.StatusInvalidCommand)
	})
	t.Run("a reused video stream narrows to the intersection", func(t *testing.T) {
		a, m := newChipAvStream(t)
		m.videos = -5 // room for more streams
		_, st := invokeStream(a, csdef.CmdVideoStreamAllocate, videoAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		req := videoAllocate()
		req.MinFrameRate, req.MaxFrameRate = 60, 90
		got, ok := a.ReusableVideoStreamID(csdef.VideoStreamStruct{
			VideoCodec: req.VideoCodec, MinFrameRate: 60, MaxFrameRate: 90, MinResolution: req.MinResolution,
			MaxResolution: req.MaxResolution, MinBitRate: req.MinBitRate, MaxBitRate: req.MaxBitRate, KeyFrameInterval: req.KeyFrameInterval,
		})
		if !ok || got != 1 {
			t.Fatalf("reusable %d %v", got, ok)
		}
		if _, ok := a.ReusableVideoStreamID(csdef.VideoStreamStruct{VideoCodec: csdef.VideoCodecHevc}); ok {
			t.Fatal("an HEVC stream is reusable")
		}
		m.videoN = 0 // the port hands out id 1 again: a reuse
		_, st = invokeStream(a, csdef.CmdVideoStreamAllocate, req)
		wantCode(t, "reuse", st, contract.StatusSuccess)
		if s := a.VideoStreams(); len(s) != 1 || s[0].MinFrameRate != 60 || s[0].MaxFrameRate != 90 {
			t.Fatalf("streams %+v", s)
		}
		m.videoN = 0
		_, st = invokeStream(a, csdef.CmdVideoStreamAllocate, req)
		wantCode(t, "reuse unchanged", st, contract.StatusSuccess)
		want := []csdef.StreamAllocationAction{csdef.StreamNewAllocation, csdef.StreamModification, csdef.StreamReuse}
		if len(m.allocated) != 3 || m.allocated[0] != want[0] || m.allocated[1] != want[1] || m.allocated[2] != want[2] {
			t.Fatalf("actions %v", m.allocated)
		}
	})
	t.Run("a reused snapshot stream narrows its resolution", func(t *testing.T) {
		a, m := newChipAvStream(t)
		m.snapshots = -5
		_, st := invokeStream(a, csdef.CmdSnapshotStreamAllocate, snapshotAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		if id, ok := a.ReusableSnapshotStreamID(csdef.SnapshotStreamStruct{ImageCodec: csdef.ImageCodecJpeg, Quality: 80, FrameRate: 30, MinResolution: res(640, 480), MaxResolution: res(1280, 720)}); !ok || id != 1 {
			t.Fatalf("reusable %d %v", id, ok)
		}
		if _, ok := a.ReusableSnapshotStreamID(csdef.SnapshotStreamStruct{ImageCodec: csdef.ImageCodecJpeg, Quality: 50}); ok {
			t.Fatal("another quality is reusable")
		}
		req := snapshotAllocate()
		req.MaxResolution = res(1000, 700)
		m.snapshotN = 0
		_, st = invokeStream(a, csdef.CmdSnapshotStreamAllocate, req)
		wantCode(t, "reuse", st, contract.StatusSuccess)
		if s := a.SnapshotStreams(); len(s) != 1 || s[0].MaxResolution != res(1000, 700) {
			t.Fatalf("streams %+v", s)
		}
	})
	t.Run("a reused audio stream is left as it is", func(t *testing.T) {
		a, m := newChipAvStream(t)
		m.audios = -5
		_, st := invokeStream(a, csdef.CmdAudioStreamAllocate, audioAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		m.audioN = 0
		_, st = invokeStream(a, csdef.CmdAudioStreamAllocate, audioAllocate())
		wantCode(t, "reuse", st, contract.StatusSuccess)
		if len(a.AudioStreams()) != 1 {
			t.Fatalf("streams %+v", a.AudioStreams())
		}
	})
	t.Run("a stream in use or Internal is not deallocated (CameraAVStreamManagementCluster.h:833-861)", func(t *testing.T) {
		a, _ := newChipAvStream(t, func(cfg *camera.AvStreamConfig) {
			cfg.AllocatedAudioStreams = []csdef.AudioStreamStruct{{AudioStreamId: 7, StreamUsage: csdef.StreamUsageInternal, ChannelCount: 1, SampleRate: 1, BitRate: 1, BitDepth: 8}}
			cfg.AllocatedVideoStreams = []csdef.VideoStreamStruct{{
				VideoStreamId: 8, StreamUsage: csdef.StreamUsageInternal, MinFrameRate: 1, MaxFrameRate: 1,
				MinResolution: res(1, 1), MaxResolution: res(1, 1), MinBitRate: 1, MaxBitRate: 1, WatermarkEnabled: bptr(false),
			}}
		})
		_, st := invokeStream(a, csdef.CmdAudioStreamDeallocate, csdef.AudioStreamDeallocateRequest{AudioStreamId: 7})
		wantCode(t, "Internal audio", st, contract.StatusDynamicConstraintError)
		_, st = invokeStream(a, csdef.CmdVideoStreamModify, csdef.VideoStreamModifyRequest{VideoStreamId: 8, WatermarkEnabled: bptr(true)})
		wantCode(t, "Internal video", st, contract.StatusDynamicConstraintError)
		if err := a.AcquireStream(context.Background(), csdef.StreamKindVideo, 8); err != nil {
			t.Fatal(err)
		}
		_, st = invokeStream(a, csdef.CmdVideoStreamDeallocate, csdef.VideoStreamDeallocateRequest{VideoStreamId: 8})
		wantCode(t, "video in use", st, contract.StatusInvalidInState)
		_, st = invokeStream(a, csdef.CmdSnapshotStreamAllocate, snapshotAllocate())
		wantCode(t, "snapshot", st, contract.StatusSuccess)
		if err := a.AcquireStream(context.Background(), csdef.StreamKindSnapshot, 1); err != nil {
			t.Fatal(err)
		}
		_, st = invokeStream(a, csdef.CmdSnapshotStreamDeallocate, csdef.SnapshotStreamDeallocateRequest{SnapshotStreamId: 1})
		wantCode(t, "snapshot in use", st, contract.StatusInvalidInState)
	})
	t.Run("a snapshot stream on a video stream is not modifiable (CameraAVStreamManagementCluster.h:867-895)", func(t *testing.T) {
		a, _ := newChipAvStream(t)
		_, st := invokeStream(a, csdef.CmdSnapshotStreamAllocate, snapshotAllocate()) // matches the 640x480 entry, RequiresHardwareEncoder false
		wantCode(t, "allocate", st, contract.StatusSuccess)
		_, st = invokeStream(a, csdef.CmdSnapshotStreamModify, csdef.SnapshotStreamModifyRequest{SnapshotStreamId: 1, WatermarkEnabled: bptr(true)})
		wantCode(t, "modify", st, contract.StatusInvalidInState)
		if err := a.SetAttributes(context.Background(), specbase.Values{csdef.AttrSnapshotCapabilities: spec.List[csdef.SnapshotCapabilitiesStruct]{}}); err != nil {
			t.Fatal(err)
		}
		_, st = invokeStream(a, csdef.CmdSnapshotStreamModify, csdef.SnapshotStreamModifyRequest{SnapshotStreamId: 1, WatermarkEnabled: bptr(true)})
		wantCode(t, "no capability", st, contract.StatusInvalidInState)
	})
	t.Run("the capture's bound and the port's refusal", func(t *testing.T) {
		a, m := newChipAvStream(t, func(cfg *camera.AvStreamConfig) { cfg.MaxSnapshotSize = 4 })
		_, st := invokeStream(a, csdef.CmdSnapshotStreamAllocate, snapshotAllocate())
		wantCode(t, "allocate", st, contract.StatusSuccess)
		if err := a.SetAttributes(context.Background(), specbase.Values{csdef.AttrSoftLivestreamPrivacyModeEnabled: false, csdef.AttrHardPrivacyModeOn: false}); err != nil {
			t.Fatal(err)
		}
		req := csdef.CaptureSnapshotRequest{SnapshotStreamId: spec.NullOf[uint16](), RequestedResolution: res(640, 480)}
		_, st = invokeStream(a, csdef.CmdCaptureSnapshot, req)
		wantCode(t, "too large", st, contract.StatusResourceExhausted)
		m.captureErr = errors.New("sensor gone")
		_, st = invokeStream(a, csdef.CmdCaptureSnapshot, req)
		wantCode(t, "refused", st, contract.StatusFailure)
		req.RequestedResolution = res(0, 480)
		_, st = invokeStream(a, csdef.CmdCaptureSnapshot, req)
		wantCode(t, "resolution 0", st, contract.StatusConstraintError)
	})
}

func TestAvStreamHostRules(t *testing.T) {
	a, _ := newChipAvStream(t)
	if err := a.SetAttributes(context.Background(), specbase.Values{csdef.AttrAllocatedVideoStreams: spec.List[csdef.VideoStreamStruct]{}}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Fatalf("streams set by the host: %v", err)
	}
	// 1280x960 is 4:3 on a 16:9 sensor. No area of the 1920x1080 sensor: past
	// its edge, inverted, empty (IsValidViewport,
	// CameraAVStreamManagementCluster.cpp:1192-1217 at 043d5633).
	for _, vp := range []csdef.ViewportStruct{{X1: 640, Y1: 360, X2: 2560, Y2: 1440}, {X1: 65000, Y1: 65000, X2: 1384, Y2: 616}, {X2: 1920}} {
		wantCode(t, "outside the sensor", writeStream(a, csdef.AttrViewport, vp), contract.StatusConstraintError)
	}
	wantCode(t, "4:3", writeStream(a, csdef.AttrViewport, csdef.ViewportStruct{X2: 1280, Y2: 960}), contract.StatusConstraintError)
	if err := a.SetAttributes(context.Background(), specbase.Values{csdef.AttrViewport: csdef.ViewportStruct{X2: 1280, Y2: 960}}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Fatalf("host 4:3: %v", err)
	}
	// A new sensor in the same change is the one the rule reads.
	if err := a.SetAttributes(context.Background(), specbase.Values{
		csdef.AttrVideoSensorParams: csdef.VideoSensorParamsStruct{SensorWidth: 1280, SensorHeight: 960, MaxFps: 30, MaxHdrfps: ptr(uint16(30))}, // MaxHDRFPS is "HDR"
		csdef.AttrViewport:          csdef.ViewportStruct{X2: 1280, Y2: 960},
	}); err != nil {
		t.Fatalf("4:3 sensor: %v", err)
	}
	if err := a.SetAttributes(context.Background(), specbase.Values{csdef.AttrStreamUsagePriorities: []csdef.StreamUsageEnum{csdef.StreamUsageRecording}}); err != nil {
		t.Fatal(err)
	}
	if p := a.StreamUsagePriorities(); len(p) != 1 || p[0] != csdef.StreamUsageRecording {
		t.Fatalf("priorities %v", p)
	}
	_, st := invokeStream(a, csdef.CmdVideoStreamAllocate, videoAllocate())
	wantCode(t, "LiveView no longer ranked", st, contract.StatusInvalidInState)
	// The encoder budget (CameraAVStreamManagementCluster.cpp:2829-2868): one
	// encoder, 248832000 pixels/s.
	if !a.ResourceAvailable(1920*1080*30, true) {
		t.Fatal("a first stream")
	}
	if a.ResourceAvailable(248832001, false) {
		t.Fatal("beyond MaxEncodedPixelRate")
	}
	if err := a.AcquireStream(context.Background(), csdef.StreamKindAudio, 1); !errors.Is(err, camera.ErrStreamNotFound) {
		t.Fatalf("no audio stream: %v", err)
	}
}

// TestUnstatedValuesFollowTheStatedOnes: a configuration that names a sensor
// and no Viewport starts with the whole sensor, and a volume it does not name
// starts within the levels it does. What it states is held to the rule.
func TestUnstatedValuesFollowTheStatedOnes(t *testing.T) {
	t.Parallel()
	full := csdef.ViewportStruct{X2: 1920, Y2: 1080}
	for _, tc := range []struct {
		name string
		edit func(p *csdef.Patch)
		vp   csdef.ViewportStruct
		// speaker and microphone are the volume levels.
		speaker, microphone uint8
		refused             bool
	}{
		{name: "nothing stated", edit: func(p *csdef.Patch) {
			p.Viewport, p.SpeakerVolumeLevel, p.MicrophoneVolumeLevel = nil, nil, nil
		}, vp: full, speaker: 1, microphone: 1},
		{name: "another sensor", edit: func(p *csdef.Patch) {
			p.Viewport, p.VideoSensorParams = nil, &csdef.VideoSensorParamsStruct{SensorWidth: 1280, SensorHeight: 960, MaxFps: 30, MaxHdrfps: new(uint16(30))}
		}, vp: csdef.ViewportStruct{X2: 1280, Y2: 960}, speaker: 1, microphone: 1},
		{name: "a volume within the levels", edit: func(p *csdef.Patch) {
			p.SpeakerVolumeLevel, p.SpeakerMinLevel = nil, new(uint8(0))
		}, vp: full, speaker: 0, microphone: 1},
		{name: "a stated part of the sensor", edit: func(p *csdef.Patch) {
			p.Viewport = &csdef.ViewportStruct{X1: 640, Y1: 360, X2: 1920, Y2: 1080}
		}, vp: csdef.ViewportStruct{X1: 640, Y1: 360, X2: 1920, Y2: 1080}, speaker: 1, microphone: 1},
		{name: "a stated empty one", edit: func(p *csdef.Patch) { p.Viewport = &csdef.ViewportStruct{} }, refused: true},
		{name: "a stated one beyond the sensor", edit: func(p *csdef.Patch) {
			p.Viewport = &csdef.ViewportStruct{X2: 3840, Y2: 2160}
		}, refused: true},
		{name: "no sensor", edit: func(p *csdef.Patch) { p.Viewport, p.VideoSensorParams = nil, nil }, refused: true},
		{name: "a sensor below the minimum", edit: func(p *csdef.Patch) {
			p.Viewport, p.VideoSensorParams = nil, &csdef.VideoSensorParamsStruct{SensorWidth: 320, SensorHeight: 240, MaxFps: 30, MaxHdrfps: new(uint16(30))}
		}, refused: true},
		{name: "a stated volume below the levels", edit: func(p *csdef.Patch) { p.SpeakerVolumeLevel = new(uint8(0)) }, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := chipAvStreamConfig(&mockStreams{})
			tc.edit(&cfg.Initial)
			a, err := camera.NewAvStream(cfg)
			if tc.refused {
				if !errors.Is(err, camera.ErrAvStreamConfig) {
					t.Fatalf("err %v, want ErrAvStreamConfig", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if vp := readStream[csdef.ViewportStruct](t, a, csdef.AttrViewport); vp != tc.vp {
				t.Errorf("Viewport %+v, want %+v", vp, tc.vp)
			}
			if v := readStream[uint8](t, a, csdef.AttrSpeakerVolumeLevel); v != tc.speaker {
				t.Errorf("SpeakerVolumeLevel %d, want %d", v, tc.speaker)
			}
			if v := readStream[uint8](t, a, csdef.AttrMicrophoneVolumeLevel); v != tc.microphone {
				t.Errorf("MicrophoneVolumeLevel %d, want %d", v, tc.microphone)
			}
		})
	}
}
