// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/camera-av-stream-management-server/CameraAVStreamManagementCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

// Structure: parallel to examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp (connectedhomeip) — pin lifts are followed function by function.

package camera

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/camera-av-stream-management-server/CameraAVStreamManagementCluster.cpp: the checks of the configuration and the commands;
//   - src/app/clusters/camera-av-stream-management-server/CameraAVStreamManagementCluster.h: the bounds and the check of a stream before a change;
//   - examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp: the rules cited below.

// DefaultMaxSnapshotSize bounds a captured image when the configuration
// names no bound: chip answers RESOURCE_EXHAUSTED for an image larger than
// its large-message payload less 100 bytes of room for the response's
// other fields (CameraAVStreamManagementCluster.h:53-55,
// kMaxSnapshotImageSize); here the large-message bound is the session's
// MaxTCPMessageSize fallback (matter.js's 64000, [sessionparams]).
const DefaultMaxSnapshotSize = int(sessionparams.DefaultMaxTCPMessageSize) - 100

// Configuration and reference-count errors.
var (
	// ErrAvStreamConfig reports a configuration chip's Startup refuses or
	// the cluster's model does not hold.
	ErrAvStreamConfig = errors.New("camera: CameraAvStreamManagement configuration outside the cluster's model")
	// ErrNoStreamPort: VDO without a VideoStreamPort, ADO without an
	// AudioStreamPort, or SNP without a SnapshotStreamPort and a
	// SnapshotCapturePort.
	ErrNoStreamPort = errors.New("camera: VDO needs a VideoStreamPort, ADO an AudioStreamPort, SNP a SnapshotStreamPort and a SnapshotCapturePort")
	// ErrStreamNotFound: no allocated stream of the id (chip's
	// CHIP_ERROR_NOT_FOUND).
	ErrStreamNotFound = errors.New("camera: no allocated stream of the id")
	// ErrStreamRefCount: a reference count would leave 0..255 (chip's
	// CHIP_ERROR_INVALID_INTEGER_VALUE).
	ErrStreamRefCount = errors.New("camera: the stream's reference count would leave its range")
)

// The optional attributes chip's server takes (its OptionalAttribute set,
// CameraAVStreamManagementCluster.h:378-388).
var avStreamOptional = []datatype.AttributeID{
	csdef.AttrHardPrivacyModeOn, csdef.AttrNightVisionIllum, csdef.AttrMicrophoneAgcEnabled,
	csdef.AttrImageRotation, csdef.AttrImageFlipHorizontal, csdef.AttrImageFlipVertical,
	csdef.AttrStatusLightEnabled, csdef.AttrStatusLightBrightness,
}

// AvStreamConfig carries the construction parameters of an [AvStream].
type AvStreamConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features csdef.Feature
	// Attributes are the optional attributes served, among
	// HardPrivacyModeOn, NightVisionIllum, MicrophoneAgcEnabled,
	// ImageRotation, ImageFlipHorizontal, ImageFlipVertical,
	// StatusLightEnabled and StatusLightBrightness.
	Attributes []datatype.AttributeID
	// Initial are the values the server starts with — the capabilities
	// and limits (MaxConcurrentEncoders … MaxNetworkBandwidth,
	// SupportedStreamUsages) and the settings the host persisted — set
	// as [AvStream.SetAttributes] sets them.
	Initial csdef.Patch
	// StreamUsagePriorities is the ranked list of stream usages; nil
	// starts with SupportedStreamUsages, as chip's InitArguments pass the
	// same list for both.
	StreamUsagePriorities []csdef.StreamUsageEnum
	// The streams the host persisted; their reference counts start at 0
	// (chip LoadAllocatedStreams, CameraAVStreamManagementCluster.cpp:
	// 1946-1950).
	AllocatedVideoStreams    []csdef.VideoStreamStruct
	AllocatedAudioStreams    []csdef.AudioStreamStruct
	AllocatedSnapshotStreams []csdef.SnapshotStreamStruct
	// The ports: VDO needs Video, ADO Audio, SNP Snapshot and Capture.
	Video    csdef.VideoStreamPort
	Audio    csdef.AudioStreamPort
	Snapshot csdef.SnapshotStreamPort
	Capture  csdef.SnapshotCapturePort
	// MaxSnapshotSize bounds a captured image; 0 is
	// [DefaultMaxSnapshotSize].
	MaxSnapshotSize int
}

// AvStream implements [contract.ClusterServer] for
// CameraAvStreamManagement: chip's server logic over the generated server
// — the allocated video, audio and snapshot streams, validated against the
// cluster's rules and the capabilities before the host's port allocates
// them, reused and narrowed by the id the port returns, reference-counted
// for the transports that use them; the ranked stream priorities; the
// viewport's aspect-ratio rule; and the snapshot capture behind the
// privacy modes. The rules are connectedhomeip's
// CameraAVStreamManagementCluster.cpp at 043d5633 (matter.js's server is
// the generated behaviour).
type AvStream struct {
	*specserver.Elements
	specserver.SelfHeld

	srv      *specserver.Server
	video    csdef.VideoStreamPort
	audio    csdef.AudioStreamPort
	snapshot csdef.SnapshotStreamPort
	capture  csdef.SnapshotCapturePort
	maxImage int

	// op serialises the commands from their checks through the port to
	// their commit ([serial]); pub serialises each change of the streams
	// or the priorities with its publication ([AvStream.change]); mu
	// guards the streams and the priorities.
	// Nothing is told under op or pub (reentry): each change is told
	// after both are released ([begin], [holdOp]).
	op  sync.Mutex
	pub sync.Mutex
	mu  sync.Mutex
	// leaving are the streams a Deallocate passed its checks for and is
	// waiting on the port about: an increment of their count is refused
	// as for a stream already gone, so none takes a user while it goes.
	leaving map[streamKey]bool
	avStreamState
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*AvStream)(nil)
	_ contract.ClusterDataVersion      = (*AvStream)(nil)
	_ contract.AttributeChangeNotifier = (*AvStream)(nil)
	_ specserver.AttributeSetter       = (*AvStream)(nil)
	_ specserver.Restorer              = (*AvStream)(nil)
	_ specserver.CommandRegistrar      = (*AvStream)(nil)
)

// NewAvStream builds a CameraAvStreamManagement server. The feature and
// optional-attribute rules are chip's ValidateConfiguration
// (CameraAVStreamManagementCluster.cpp:103-184), which its Startup runs.
func NewAvStream(cfg AvStreamConfig) (*AvStream, error) {
	if err := versiondef.Check(cfg.Version, "camera.AvStreamConfig"); err != nil {
		return nil, err
	}
	if err := checkAvStreamConfig(cfg); err != nil {
		return nil, err
	}
	f := cfg.Features
	if f&csdef.FeatureVideo != 0 && cfg.Video == nil || f&csdef.FeatureAudio != 0 && cfg.Audio == nil ||
		f&csdef.FeatureSnapshot != 0 && (cfg.Snapshot == nil || cfg.Capture == nil) {
		return nil, ErrNoStreamPort
	}
	a := &AvStream{
		video: cfg.Video, audio: cfg.Audio, snapshot: cfg.Snapshot, capture: cfg.Capture,
		maxImage: cfg.MaxSnapshotSize,
	}
	if a.maxImage <= 0 {
		a.maxImage = DefaultMaxSnapshotSize
	}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		csdef.CmdVideoStreamAllocate:      serial(&a.op, a.videoStreamAllocate),
		csdef.CmdVideoStreamModify:        serial(&a.op, a.videoStreamModify),
		csdef.CmdVideoStreamDeallocate:    serial(&a.op, a.videoStreamDeallocate),
		csdef.CmdAudioStreamAllocate:      serial(&a.op, a.audioStreamAllocate),
		csdef.CmdAudioStreamDeallocate:    serial(&a.op, a.audioStreamDeallocate),
		csdef.CmdSnapshotStreamAllocate:   serial(&a.op, a.snapshotStreamAllocate),
		csdef.CmdSnapshotStreamModify:     serial(&a.op, a.snapshotStreamModify),
		csdef.CmdSnapshotStreamDeallocate: serial(&a.op, a.snapshotStreamDeallocate),
		csdef.CmdSetStreamPriorities:      serial(&a.op, a.setStreamPriorities),
		csdef.CmdCaptureSnapshot:          serial(&a.op, a.captureSnapshot),
	}
	opts := specserver.Selection{Features: uint32(f), Attributes: slices.Clone(cfg.Attributes)}
	srv, err := specserver.New(csdef.Definition(cfg.Version), opts, specserver.Config{
		Handlers: handlers, WriteRule: a.writeRule,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAvStreamConfig, err)
	}
	a.srv, a.Elements, a.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	// no request: the constructor's initial stores, before any observer.
	ctx := context.Background()
	defaults := chipDefaults(csdef.Definition(cfg.Version))
	if err := srv.SetAttributes(ctx, specbase.Values(published(a.Elements, defaults, slices.Collect(maps.Keys(defaults))))); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAvStreamConfig, err)
	}
	if initial := cfg.Initial.AttributeValues(); len(initial) > 0 {
		if err := a.SetAttributes(ctx, specbase.Values(initial)); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrAvStreamConfig, err)
		}
	}
	if err := srv.SetAttributes(ctx, specbase.Values(a.unstated(cfg))); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAvStreamConfig, err)
	}
	if err := a.checkInitial(cfg); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAvStreamConfig, err)
	}
	a.priorities = slices.Clone(cfg.StreamUsagePriorities)
	if a.priorities == nil {
		a.priorities = a.supportedStreamUsages()
	}
	a.videos, a.audios, a.snapshots = deepcopy.Each(cfg.AllocatedVideoStreams), slices.Clone(cfg.AllocatedAudioStreams), deepcopy.Each(cfg.AllocatedSnapshotStreams)
	a.unuse()
	initial := a.clone() // the store's own
	if err := srv.SetAttributes(ctx, specbase.Values(published(a.Elements, initial.attributes(), streamAttributes))); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAvStreamConfig, err)
	}
	return a, nil
}

// maxAudioLevel is the highest speaker and microphone level (chip
// kMaxSpeakerLevel, kMaxMicrophoneLevel).
const maxAudioLevel = uint8(254)

// chipDefaults are chip's starting values (CameraAVStreamManagementCluster.h:429-494,
// InitArguments, and :401-427, DefaultAttributeValues) of the attributes whose
// definition names no default; a definition's default (matter.js's model)
// stands where it names one.
func chipDefaults(def *spec.Cluster) map[datatype.AttributeID]any {
	all := map[datatype.AttributeID]any{
		csdef.AttrMaxConcurrentEncoders:            uint8(0),
		csdef.AttrMaxEncodedPixelRate:              uint32(0),
		csdef.AttrNightVisionUsesInfrared:          false,
		csdef.AttrMaxContentBufferSize:             uint32(0),
		csdef.AttrTwoWayTalkSupport:                csdef.TwoWayTalkSupportTypeNotSupported,
		csdef.AttrMaxNetworkBandwidth:              uint32(0),
		csdef.AttrCurrentFrameRate:                 uint16(0),
		csdef.AttrHdrModeEnabled:                   false,
		csdef.AttrSoftRecordingPrivacyModeEnabled:  false,
		csdef.AttrSoftLivestreamPrivacyModeEnabled: false,
		csdef.AttrHardPrivacyModeOn:                false,
		csdef.AttrNightVision:                      csdef.TriStateAutoOn,
		csdef.AttrNightVisionIllum:                 csdef.TriStateAutoOn,
		csdef.AttrViewport:                         csdef.ViewportStruct{},
		csdef.AttrSpeakerMuted:                     false,
		csdef.AttrSpeakerVolumeLevel:               uint8(0),
		csdef.AttrSpeakerMaxLevel:                  maxAudioLevel,
		csdef.AttrSpeakerMinLevel:                  uint8(0),
		csdef.AttrMicrophoneMuted:                  false,
		csdef.AttrMicrophoneVolumeLevel:            uint8(0),
		csdef.AttrMicrophoneMaxLevel:               maxAudioLevel,
		csdef.AttrMicrophoneMinLevel:               uint8(0),
		csdef.AttrMicrophoneAgcEnabled:             false,
		csdef.AttrImageRotation:                    uint16(0),
		csdef.AttrImageFlipHorizontal:              false,
		csdef.AttrImageFlipVertical:                false,
		csdef.AttrLocalVideoRecordingEnabled:       false,
		csdef.AttrLocalSnapshotRecordingEnabled:    false,
		csdef.AttrStatusLightEnabled:               false,
		csdef.AttrStatusLightBrightness:            csdef.ThreeLevelAutoMedium,
	}
	for id := range all {
		if a := def.Attribute(id); a == nil || a.Default != nil {
			delete(all, id)
		}
	}
	return all
}

// unstated are the starting values that follow what cfg states, for those it
// leaves out: the Viewport is the whole sensor, a volume level within its
// bounds. Without a sensor there is no such Viewport, and checkInitial refuses
// the configuration. This is the module's own; connectedhomeip refuses a
// Viewport of zeroes, its default (CameraAVStreamManagementCluster.h:396-410
// at 043d5633), and its camera app states one of the sensor's size.
func (a *AvStream) unstated(cfg AvStreamConfig) map[datatype.AttributeID]any {
	stated := cfg.Initial.AttributeValues()
	values := map[datatype.AttributeID]any{}
	if _, ok := stated[csdef.AttrViewport]; !ok && cfg.Features&csdef.FeatureVideo != 0 {
		sensor := stored[csdef.VideoSensorParamsStruct](a, csdef.AttrVideoSensorParams)
		values[csdef.AttrViewport] = csdef.ViewportStruct{X2: sensor.SensorWidth, Y2: sensor.SensorHeight}
	}
	level := func(minID, levelID, maxID datatype.AttributeID) {
		if _, ok := stated[levelID]; !ok {
			values[levelID] = max(stored[uint8](a, minID), min(stored[uint8](a, levelID), stored[uint8](a, maxID)))
		}
	}
	if cfg.Features&csdef.FeatureSpeaker != 0 {
		level(csdef.AttrSpeakerMinLevel, csdef.AttrSpeakerVolumeLevel, csdef.AttrSpeakerMaxLevel)
	}
	if cfg.Features&csdef.FeatureAudio != 0 {
		level(csdef.AttrMicrophoneMinLevel, csdef.AttrMicrophoneVolumeLevel, csdef.AttrMicrophoneMaxLevel)
	}
	return values
}

// checkInitial holds the values the server starts with to the rules a
// write is held to, the Viewport's and the levels'. Mirrors
// connectedhomeip CameraAVStreamManagementCluster.cpp:187-216 at 043d5633
// (ValidateConfiguration); the bound of ImageRotation is the definition's.
func (a *AvStream) checkInitial(cfg AvStreamConfig) error {
	if cfg.Features&csdef.FeatureVideo != 0 {
		if err := a.checkViewport(stored[csdef.ViewportStruct](a, csdef.AttrViewport)); err != nil {
			return fmt.Errorf("camera: the initial Viewport: %w", err)
		}
	}
	levels := func(name string, minID, levelID, maxID datatype.AttributeID) error {
		low, level, high := stored[uint8](a, minID), stored[uint8](a, levelID), stored[uint8](a, maxID)
		if low > level || level > high || high > maxAudioLevel {
			return fmt.Errorf("camera: the initial %s level %d is not within %d to %d, at most %d", name, level, low, high, maxAudioLevel)
		}
		return nil
	}
	if cfg.Features&csdef.FeatureSpeaker != 0 {
		if err := levels("speaker", csdef.AttrSpeakerMinLevel, csdef.AttrSpeakerVolumeLevel, csdef.AttrSpeakerMaxLevel); err != nil {
			return err
		}
	}
	if cfg.Features&csdef.FeatureAudio != 0 {
		return levels("microphone", csdef.AttrMicrophoneMinLevel, csdef.AttrMicrophoneVolumeLevel, csdef.AttrMicrophoneMaxLevel)
	}
	return nil
}

// checkAvStreamConfig is the feature and attribute part of chip's
// ValidateConfiguration: at least one of VDO, ADO and SNP; ICTL, WMARK,
// OSD and HDR need VDO or SNP; SPKR needs ADO; NightVisionIllum needs NV,
// MicrophoneAgcEnabled ADO; the image attributes need ICTL and ICTL needs
// one of them (CameraAVStreamManagementCluster.cpp:113-184). Of the
// optional attributes, only the ones chip knows are taken.
func checkAvStreamConfig(cfg AvStreamConfig) error {
	f := cfg.Features
	has := func(id datatype.AttributeID) bool { return slices.Contains(cfg.Attributes, id) }
	mandatory, err := specserver.NewElements(csdef.Definition(cfg.Version), specserver.Selection{Features: uint32(f)})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAvStreamConfig, err)
	}
	for _, id := range cfg.Attributes {
		if !slices.Contains(avStreamOptional, id) && !mandatory.Serves(id) {
			return fmt.Errorf("%w: attribute 0x%04X is no optional attribute chip's server serves", ErrAvStreamConfig, id)
		}
	}
	imageAttrs := has(csdef.AttrImageFlipHorizontal) || has(csdef.AttrImageFlipVertical) || has(csdef.AttrImageRotation)
	switch {
	case f&(csdef.FeatureVideo|csdef.FeatureAudio|csdef.FeatureSnapshot) == 0:
		return fmt.Errorf("%w: none of VDO, ADO and SNP", ErrAvStreamConfig)
	case f&(csdef.FeatureImageControl|csdef.FeatureWatermark|csdef.FeatureOnScreenDisplay|csdef.FeatureHighDynamicRange) != 0 &&
		f&(csdef.FeatureVideo|csdef.FeatureSnapshot) == 0:
		return fmt.Errorf("%w: ICTL, WMARK, OSD and HDR need VDO or SNP", ErrAvStreamConfig)
	case f&csdef.FeatureSpeaker != 0 && f&csdef.FeatureAudio == 0:
		return fmt.Errorf("%w: SPKR needs ADO", ErrAvStreamConfig)
	case has(csdef.AttrNightVisionIllum) && f&csdef.FeatureNightVision == 0:
		return fmt.Errorf("%w: NightVisionIllum needs NV", ErrAvStreamConfig)
	case has(csdef.AttrMicrophoneAgcEnabled) && f&csdef.FeatureAudio == 0:
		return fmt.Errorf("%w: MicrophoneAgcEnabled needs ADO", ErrAvStreamConfig)
	case imageAttrs && f&csdef.FeatureImageControl == 0:
		return fmt.Errorf("%w: ImageRotation and the image flips need ICTL", ErrAvStreamConfig)
	case f&csdef.FeatureImageControl != 0 && !imageAttrs:
		return fmt.Errorf("%w: ICTL needs ImageRotation or an image flip", ErrAvStreamConfig)
	}
	return nil
}

// avStreamState is what a change edits: the allocated streams and the ranked
// usages.
type avStreamState struct {
	videos     []csdef.VideoStreamStruct
	audios     []csdef.AudioStreamStruct
	snapshots  []csdef.SnapshotStreamStruct
	priorities []csdef.StreamUsageEnum
}

// streamAttributes publish an avStreamState.
var streamAttributes = []datatype.AttributeID{
	csdef.AttrAllocatedVideoStreams, csdef.AttrAllocatedAudioStreams, csdef.AttrAllocatedSnapshotStreams, csdef.AttrStreamUsagePriorities,
}

// clone is a copy an edit may write to; an AudioStreamStruct has no list or
// pointer.
func (a avStreamState) clone() avStreamState {
	return avStreamState{
		videos: deepcopy.Each(a.videos), audios: slices.Clone(a.audios),
		snapshots: deepcopy.Each(a.snapshots), priorities: slices.Clone(a.priorities),
	}
}

// attributes is the value of every attribute the state is published in.
func (a *avStreamState) attributes() map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		csdef.AttrAllocatedVideoStreams:    spec.List[csdef.VideoStreamStruct](nonNil(a.videos)),
		csdef.AttrAllocatedAudioStreams:    spec.List[csdef.AudioStreamStruct](nonNil(a.audios)),
		csdef.AttrAllocatedSnapshotStreams: spec.List[csdef.SnapshotStreamStruct](nonNil(a.snapshots)),
		csdef.AttrStreamUsagePriorities:    nonNil(a.priorities),
	}
}

// videoStream, audioStream and snapshotStream are the allocated stream of an
// id, nil for none.
func (a *avStreamState) videoStream(id uint16) *csdef.VideoStreamStruct {
	return entry(a.videos, func(s *csdef.VideoStreamStruct) bool { return s.VideoStreamId == id })
}

func (a *avStreamState) audioStream(id uint16) *csdef.AudioStreamStruct {
	return entry(a.audios, func(s *csdef.AudioStreamStruct) bool { return s.AudioStreamId == id })
}

func (a *avStreamState) snapshotStream(id uint16) *csdef.SnapshotStreamStruct {
	return entry(a.snapshots, func(s *csdef.SnapshotStreamStruct) bool { return s.SnapshotStreamId == id })
}

func entry[T any](list []T, is func(*T) bool) *T {
	for i := range list {
		if is(&list[i]) {
			return &list[i]
		}
	}
	return nil
}

// users is the reference count of a stream, nil for one not allocated.
func (a *avStreamState) users(key streamKey) *uint8 {
	switch key.attrID {
	case csdef.AttrAllocatedVideoStreams:
		if s := a.videoStream(key.id); s != nil {
			return &s.ReferenceCount
		}
	case csdef.AttrAllocatedAudioStreams:
		if s := a.audioStream(key.id); s != nil {
			return &s.ReferenceCount
		}
	default:
		if s := a.snapshotStream(key.id); s != nil {
			return &s.ReferenceCount
		}
	}
	return nil
}

// unuse sets every reference count to 0: a stream a host persisted has no
// user yet.
func (a *avStreamState) unuse() {
	for i := range a.videos {
		a.videos[i].ReferenceCount = 0
	}
	for i := range a.audios {
		a.audios[i].ReferenceCount = 0
	}
	for i := range a.snapshots {
		a.snapshots[i].ReferenceCount = 0
	}
}

// streamKey names a stream: its list attribute and its id.
type streamKey struct {
	attrID datatype.AttributeID
	id     uint16
}

// leave marks the stream as leaving, unless a user counted on it since
// the Deallocate's check (INVALID_IN_STATE, as the check answers): the
// mark and the count are read under pub and mu, so no increment slips in
// between, nor lands after the read. The returned function clears the mark once the port answered
// and the table changed or not.
func (a *AvStream) leave(key streamKey) (func(), error) {
	// pub first: an increment still publishing is not in the state until its
	// change lands, so the count is read only after it (op → pub → mu, the
	// order of serial and change).
	a.pub.Lock()
	defer a.pub.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if n := a.users(key); n != nil && *n > 0 {
		return nil, spec.Errorf(contract.StatusInvalidInState, "CameraAvStreamManagement: stream %d still in use", key.id)
	}
	if a.leaving == nil {
		a.leaving = map[streamKey]bool{}
	}
	a.leaving[key] = true
	return func() {
		a.mu.Lock()
		delete(a.leaving, key)
		a.mu.Unlock()
	}, nil
}

// change runs edit on a copy of the state ([kept.change]); edit returns the
// attributes it changed — chip's PersistAndNotify
// (CameraAVStreamManagementCluster.cpp:1873-1883), the persistence being the
// host's.
func (a *AvStream) change(ctx context.Context, origin contract.Origin, edit func(next *avStreamState) []datatype.AttributeID) error {
	if err := a.table().change(ctx, a.srv, origin, func(next *avStreamState) map[datatype.AttributeID]any {
		ids := edit(next)
		value := next.clone() // the store's own
		return published(a.Elements, value.attributes(), ids)
	}); err != nil {
		return fmt.Errorf("camera: CameraAvStreamManagement: %w", err)
	}
	return nil
}

func (a *AvStream) table() kept[avStreamState] {
	return kept[avStreamState]{pub: &a.pub, mu: &a.mu, state: &a.avStreamState, clone: avStreamState.clone}
}

// undoAtPort undoes at the port what it created for a command whose
// commit was refused (cause, the command's FAILURE) and returns that
// FAILURE: without it the port's stream or zone would run on with no table
// entry, and a controller's Deallocate or RemoveZone would answer
// NOT_FOUND. A reused stream is not undone, as the table still holds it.
// The port's error, if any, joins the FAILURE's message.
func undoAtPort(cause error, undo func() error) error {
	if err := observe.Caught(undo); err != nil {
		observe.LogPanic(nil, "camera.panic", "undo", err)
		return spec.Errorf(contract.StatusFailure, "%w (undoing it at the port: %s)", cause, err.Error())
	}
	return cause
}

// commandChange is [AvStream.change] for a command: a refused value
// answers FAILURE.
func (a *AvStream) commandChange(ctx context.Context, edit func(next *avStreamState) []datatype.AttributeID) error {
	if err := a.change(ctx, contract.OriginCommand, edit); err != nil {
		return commitError(err)
	}
	return nil
}

// stored returns attribute id's value as T; the zero T when the server
// does not hold one.
func stored[T any](a *AvStream, id datatype.AttributeID) T {
	var t T
	if v, ok := a.srv.Value(id); ok {
		spec.Assign(&t, v)
	}
	return t
}

func (a *AvStream) supportedStreamUsages() []csdef.StreamUsageEnum {
	return stored[[]csdef.StreamUsageEnum](a, csdef.AttrSupportedStreamUsages)
}

func (a *AvStream) snapshotCapabilities() []csdef.SnapshotCapabilitiesStruct {
	return stored[[]csdef.SnapshotCapabilitiesStruct](a, csdef.AttrSnapshotCapabilities)
}

// writeRule holds a controller's write of Viewport to chip's rule; the
// other writes are the definition's (their constraints are the levels'
// ranges and the rotation's bound, as chip's setters check them,
// CameraAVStreamManagementCluster.cpp:1240-1318).
func (a *AvStream) writeRule(_ context.Context, attrID datatype.AttributeID, value any) error {
	if attrID != csdef.AttrViewport {
		return nil
	}
	var vp csdef.ViewportStruct
	if !spec.Assign(&vp, value) {
		return spec.Errorf(contract.StatusConstraintError, "CameraAvStreamManagement: Viewport %T", value)
	}
	return a.checkViewport(vp)
}

// checkViewport is chip's IsValidViewport: the viewport is an area of the
// sensor, no smaller than MinViewportResolution, and has the sensor's
// aspect ratio to two decimal places, each CONSTRAINT_ERROR otherwise.
// Mirrors chip CameraAVStreamManagementCluster.cpp:1192-1216 at 043d5633,
// including its float32 ratio.
func (a *AvStream) checkViewport(vp csdef.ViewportStruct) error {
	return viewportRule(vp, stored[csdef.VideoResolutionStruct](a, csdef.AttrMinViewportResolution),
		stored[csdef.VideoSensorParamsStruct](a, csdef.AttrVideoSensorParams))
}

func viewportRule(vp csdef.ViewportStruct, minRes csdef.VideoResolutionStruct, sensor csdef.VideoSensorParamsStruct) error {
	if vp.X1 >= vp.X2 || vp.Y1 >= vp.Y2 || vp.X2 > sensor.SensorWidth || vp.Y2 > sensor.SensorHeight {
		return spec.Errorf(contract.StatusConstraintError, "CameraAvStreamManagement: Viewport (%d,%d)-(%d,%d) is no area of the sensor's %dx%d",
			vp.X1, vp.Y1, vp.X2, vp.Y2, sensor.SensorWidth, sensor.SensorHeight)
	}
	w, h := vp.X2-vp.X1, vp.Y2-vp.Y1
	if w < minRes.Width || h < minRes.Height {
		return spec.Errorf(contract.StatusConstraintError, "CameraAvStreamManagement: Viewport %dx%d below %dx%d", w, h, minRes.Width, minRes.Height)
	}
	if aspectRatio(w, h) != aspectRatio(sensor.SensorWidth, sensor.SensorHeight) {
		return spec.Errorf(contract.StatusConstraintError, "CameraAvStreamManagement: Viewport %dx%d has not the sensor's aspect ratio", w, h)
	}
	return nil
}

// aspectRatio is w/h floored to two decimal places in float32, as chip
// computes it (floorf, CameraAVStreamManagementCluster.cpp:1212-1214 at
// 043d5633).
func aspectRatio(w, h uint16) float32 {
	return float32(math.Floor(float64(float32(w)/float32(h)*100))) / 100
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own
// change — a capability, a limit, a setting it persisted, the frame rate or
// the hard privacy switch (chip's setters) — checked against the definition,
// and a Viewport against chip's rule; StreamUsagePriorities sets the ranked
// list (chip SetStreamUsagePriorities,
// CameraAVStreamManagementCluster.cpp:323-332). The allocated streams are the
// server's ([specserver.ErrNotHeld]): the persisted ones arrive through
// [AvStreamConfig]. All or nothing. ctx is the host's: entered
// (internal/hostcall.Enter), the change's observers see it, and the call is
// not abortable.
func (a *AvStream) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	ids := slices.Sorted(maps.Keys(values))
	rest := make(map[datatype.AttributeID]any, len(values))
	var priorities []csdef.StreamUsageEnum
	setPriorities := false
	for _, id := range ids {
		switch id {
		case csdef.AttrAllocatedVideoStreams, csdef.AttrAllocatedAudioStreams, csdef.AttrAllocatedSnapshotStreams:
			return fmt.Errorf("%w: camera: attribute 0x%04X is the server's allocated streams", specserver.ErrNotHeld, id)
		case csdef.AttrStreamUsagePriorities:
			if _, err := a.CheckSet(id, values[id], nil); err != nil {
				return err
			}
			if !spec.Assign(&priorities, values[id]) {
				return fmt.Errorf("%w: camera: StreamUsagePriorities %T", specserver.ErrInvalidValue, values[id])
			}
			setPriorities = true
		default:
			rest[id] = values[id]
		}
	}
	if v, ok := rest[csdef.AttrViewport]; ok {
		var vp csdef.ViewportStruct
		if !spec.Assign(&vp, v) {
			return fmt.Errorf("%w: camera: Viewport %T", specserver.ErrInvalidValue, v)
		}
		// The rule reads the sensor and the minimum as they are after
		// this change.
		if err := a.checkViewportWith(vp, rest); err != nil {
			return fmt.Errorf("%w: %w", specserver.ErrInvalidValue, err)
		}
	}
	if setPriorities {
		rest[csdef.AttrStreamUsagePriorities] = nonNil(priorities)
	}
	return a.table().change(ctx, a.srv, contract.OriginHostSet, func(next *avStreamState) map[datatype.AttributeID]any {
		if setPriorities {
			next.priorities = slices.Clone(priorities)
		}
		return rest
	})
}

// RestoreAttributes implements [specserver.Restorer]: the values a store
// kept across a restart. The allocated streams are taken as
// [AvStreamConfig] takes them, their reference counts at 0 (chip
// LoadAllocatedStreams, CameraAVStreamManagementCluster.cpp:1946-1950);
// every other value is set as [AvStream.SetAttributes] sets it. A stream
// list the definition refuses refuses the whole restore, before anything
// is set. A Viewport the rule refuses — kept by a release that took it, or
// for another sensor — is passed over and the configured one stays, as in
// connectedhomeip (CameraAVStreamManagementCluster.cpp:1482-1505 at
// 043d5633). ctx is the host's, entered as [AvStream.SetAttributes] enters it.
func (a *AvStream) RestoreAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	rest := make(map[datatype.AttributeID]any, len(values))
	var (
		videos    []csdef.VideoStreamStruct
		audios    []csdef.AudioStreamStruct
		snapshots []csdef.SnapshotStreamStruct
		streams   []datatype.AttributeID
	)
	for _, id := range slices.Sorted(maps.Keys(values)) {
		var err error
		switch id {
		case csdef.AttrStreamUsagePriorities:
			// The stored list has no generated decoder and comes entry by
			// entry ([spec.DecodeValue]).
			if rest[id], err = restoredAs[[]csdef.StreamUsageEnum](id, values[id]); err != nil {
				return err
			}
		case csdef.AttrAllocatedVideoStreams, csdef.AttrAllocatedAudioStreams, csdef.AttrAllocatedSnapshotStreams:
			v, err := a.CheckSet(id, values[id], nil)
			if err != nil {
				return err
			}
			switch id {
			case csdef.AttrAllocatedVideoStreams:
				videos, err = restoredAs[[]csdef.VideoStreamStruct](id, v)
			case csdef.AttrAllocatedAudioStreams:
				audios, err = restoredAs[[]csdef.AudioStreamStruct](id, v)
			default:
				snapshots, err = restoredAs[[]csdef.SnapshotStreamStruct](id, v)
			}
			if err != nil {
				return err
			}
			streams = append(streams, id)
		default:
			rest[id] = values[id]
		}
	}
	if v, ok := rest[csdef.AttrViewport]; ok {
		var vp csdef.ViewportStruct
		if spec.Assign(&vp, v) && a.checkViewportWith(vp, rest) != nil {
			delete(rest, csdef.AttrViewport)
		}
	}
	if len(rest) > 0 {
		if err := a.SetAttributes(ctx, specbase.Values(rest)); err != nil {
			return err
		}
	}
	if len(streams) == 0 {
		return nil
	}
	restored := avStreamState{videos: videos, audios: audios, snapshots: snapshots}
	restored.unuse()
	return a.table().change(ctx, a.srv, contract.OriginHostSet, func(next *avStreamState) map[datatype.AttributeID]any {
		for _, id := range streams {
			switch id {
			case csdef.AttrAllocatedVideoStreams:
				next.videos = restored.videos
			case csdef.AttrAllocatedAudioStreams:
				next.audios = restored.audios
			default:
				next.snapshots = restored.snapshots
			}
		}
		value := next.clone()
		return published(a.Elements, value.attributes(), streams)
	})
}

// restoredAs is v, a value of attribute id a restore gives, as a T.
func restoredAs[T any](id datatype.AttributeID, v any) (T, error) {
	var out T
	if !spec.Assign(&out, v) {
		return out, fmt.Errorf("%w: camera: attribute 0x%04X %T", specserver.ErrInvalidValue, id, v)
	}
	return out, nil
}

// checkViewportWith is checkViewport against the sensor and the minimum
// the pending values set, the stored ones otherwise.
func (a *AvStream) checkViewportWith(vp csdef.ViewportStruct, pending map[datatype.AttributeID]any) error {
	minRes := stored[csdef.VideoResolutionStruct](a, csdef.AttrMinViewportResolution)
	sensor := stored[csdef.VideoSensorParamsStruct](a, csdef.AttrVideoSensorParams)
	if v, ok := pending[csdef.AttrMinViewportResolution]; ok {
		spec.Assign(&minRes, v)
	}
	if v, ok := pending[csdef.AttrVideoSensorParams]; ok {
		spec.Assign(&sensor, v)
	}
	return viewportRule(vp, minRes, sensor)
}

// VideoStreams returns AllocatedVideoStreams.
func (a *AvStream) VideoStreams() []csdef.VideoStreamStruct {
	a.mu.Lock()
	defer a.mu.Unlock()
	return deepcopy.Each(a.videos)
}

// AudioStreams returns AllocatedAudioStreams.
func (a *AvStream) AudioStreams() []csdef.AudioStreamStruct {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.audios)
}

// SnapshotStreams returns AllocatedSnapshotStreams.
func (a *AvStream) SnapshotStreams() []csdef.SnapshotStreamStruct {
	a.mu.Lock()
	defer a.mu.Unlock()
	return deepcopy.Each(a.snapshots)
}

// StreamUsagePriorities returns the ranked stream usages.
func (a *AvStream) StreamUsagePriorities() []csdef.StreamUsageEnum {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.priorities)
}

// SupportedStreamUsages returns SupportedStreamUsages.
func (a *AvStream) SupportedStreamUsages() []csdef.StreamUsageEnum {
	return slices.Clone(a.supportedStreamUsages())
}

// PrivacyModes returns HardPrivacyModeOn, SoftRecordingPrivacyModeEnabled
// and SoftLivestreamPrivacyModeEnabled, false where the server does not
// serve one — what the transports check before they stream (chip's
// IsHardPrivacyModeActive … in the camera app's stream manager,
// camera-av-stream-manager.cpp:318-338).
func (a *AvStream) PrivacyModes() (hard, softRecording, softLivestream bool) {
	return stored[bool](a, csdef.AttrHardPrivacyModeOn),
		stored[bool](a, csdef.AttrSoftRecordingPrivacyModeEnabled),
		stored[bool](a, csdef.AttrSoftLivestreamPrivacyModeEnabled)
}

// AcquireStream counts one more user of the stream id of kind, and
// ReleaseStream one less. A stream that is not allocated, or that a
// Deallocate is taking away, takes no user and is [ErrStreamNotFound]; a
// count beyond its range is [ErrStreamRefCount]. A transport (WebRTC, PushAV)
// counts itself so; chip's UpdateVideoStreamRefCount and its two siblings
// (CameraAVStreamManagementCluster.cpp:539-610) are the pair. ctx is the host's, entered as
// [AvStream.SetAttributes] enters it.
func (a *AvStream) AcquireStream(ctx context.Context, kind csdef.StreamKind, id uint16) error {
	return a.countUser(ctx, kind, id, true)
}

// ReleaseStream is [AvStream.AcquireStream]'s counterpart.
func (a *AvStream) ReleaseStream(ctx context.Context, kind csdef.StreamKind, id uint16) error {
	return a.countUser(ctx, kind, id, false)
}

func (a *AvStream) countUser(ctx context.Context, kind csdef.StreamKind, id uint16, more bool) error {
	ctx = hostcall.Enter(ctx)
	key, ok := keyOf(kind, id)
	if !ok {
		return ErrStreamNotFound
	}
	var refused error
	if err := a.change(ctx, contract.OriginHostSet, func(next *avStreamState) []datatype.AttributeID {
		n := next.users(key)
		switch {
		case n == nil, more && a.isLeaving(key):
			refused = ErrStreamNotFound
			return nil
		case more && *n == math.MaxUint8, !more && *n == 0:
			refused = ErrStreamRefCount
			return nil
		case more:
			*n++
		default:
			*n--
		}
		return []datatype.AttributeID{key.attrID}
	}); err != nil {
		return err
	}
	return refused
}

func (a *AvStream) isLeaving(key streamKey) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.leaving[key]
}

// keyOf is the stream id of kind; false for no kind of stream.
func keyOf(kind csdef.StreamKind, id uint16) (streamKey, bool) {
	switch kind {
	case csdef.StreamKindVideo:
		return streamKey{csdef.AttrAllocatedVideoStreams, id}, true
	case csdef.StreamKindAudio:
		return streamKey{csdef.AttrAllocatedAudioStreams, id}, true
	case csdef.StreamKindSnapshot:
		return streamKey{csdef.AttrAllocatedSnapshotStreams, id}, true
	}
	return streamKey{}, false
}

// ReusableVideoStreamID is chip's GetReusableVideoStreamId
// (CameraAVStreamManagementCluster.cpp:334-374): an allocated stream of
// the requested codec and key-frame interval whose ranges contain the
// requested ones, for a VideoStreamPort that reuses streams.
func (a *AvStream) ReusableVideoStreamID(req csdef.VideoStreamStruct) (uint16, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.videos {
		if req.VideoCodec != s.VideoCodec ||
			req.MinFrameRate < s.MinFrameRate || req.MaxFrameRate > s.MaxFrameRate ||
			req.MinResolution.Width < s.MinResolution.Width || req.MinResolution.Height < s.MinResolution.Height ||
			req.MaxResolution.Width > s.MaxResolution.Width || req.MaxResolution.Height > s.MaxResolution.Height ||
			req.MinBitRate < s.MinBitRate || req.MaxBitRate > s.MaxBitRate ||
			req.KeyFrameInterval != s.KeyFrameInterval {
			continue
		}
		return s.VideoStreamId, true
	}
	return 0, false
}

// ReusableSnapshotStreamID is chip's GetReusableSnapshotStreamId
// (CameraAVStreamManagementCluster.cpp:450-485): an allocated stream of the
// requested codec and quality whose frame rate and resolution range contain
// the requested ones.
func (a *AvStream) ReusableSnapshotStreamID(req csdef.SnapshotStreamStruct) (uint16, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.snapshots {
		if req.ImageCodec != s.ImageCodec || req.Quality != s.Quality || req.FrameRate > s.FrameRate ||
			req.MinResolution.Width < s.MinResolution.Width || req.MinResolution.Height < s.MinResolution.Height ||
			req.MaxResolution.Width > s.MaxResolution.Width || req.MaxResolution.Height > s.MaxResolution.Height {
			continue
		}
		return s.SnapshotStreamId, true
	}
	return 0, false
}

// ResourceAvailable is chip's IsResourceAvailableForStreamAllocation
// (CameraAVStreamManagementCluster.cpp:2829-2868): the allocated video
// streams, the encoded snapshot streams and the candidate stay within
// MaxEncodedPixelRate and MaxConcurrentEncoders — for a port to decide
// RESOURCE_EXHAUSTED.
func (a *AvStream) ResourceAvailable(candidateEncodedPixelRate uint32, encoderRequired bool) bool {
	maxRate := stored[uint32](a, csdef.AttrMaxEncodedPixelRate)
	maxEncoders := stored[uint8](a, csdef.AttrMaxConcurrentEncoders)
	a.mu.Lock()
	defer a.mu.Unlock()
	rate := uint64(candidateEncodedPixelRate)
	encoders := 0
	if encoderRequired {
		encoders = 1
	}
	for _, s := range a.videos {
		rate += uint64(s.MaxFrameRate) * uint64(s.MaxResolution.Height) * uint64(s.MaxResolution.Width)
	}
	for _, s := range a.snapshots {
		if s.EncodedPixels {
			rate += uint64(s.FrameRate) * uint64(s.MaxResolution.Height) * uint64(s.MaxResolution.Width)
			if s.HardwareEncoder {
				encoders++
			}
		}
	}
	return rate <= uint64(maxRate) && len(a.videos)+encoders <= int(maxEncoders)
}

// liveStreamUsage reports a usage a controller may allocate a stream for:
// Recording, Analysis or LiveView, not Internal (the request field's
// constraint, chip CameraAVStreamManagementCluster.cpp:2195-2201,
// :2377-2383).
func liveStreamUsage(u csdef.StreamUsageEnum) bool {
	return u == csdef.StreamUsageRecording || u == csdef.StreamUsageAnalysis || u == csdef.StreamUsageLiveView
}

func (a *AvStream) prioritised(u csdef.StreamUsageEnum) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Contains(a.priorities, u)
}

// optionalFieldsMatch is chip's rule that a request carries WatermarkEnabled
// exactly with WMARK and OSDEnabled exactly with OSD
// (CameraAVStreamManagementCluster.cpp:2188, :2193, :2486, :2491).
func (a *AvStream) optionalFieldsMatch(watermark, osd *bool) bool {
	return a.HasFeature(csdef.FeatureWatermark) == (watermark != nil) && a.HasFeature(csdef.FeatureOnScreenDisplay) == (osd != nil)
}

// videoStreamAllocate carries out VideoStreamAllocate. Mirrors chip
// HandleVideoStreamAllocate (CameraAVStreamManagementCluster.cpp:
// 2177-2294): the request's checks in chip's order, the port's
// allocation, then the new stream added or the reused one narrowed to the
// intersection of both ranges (UpdateVideoStreamRangeParams, :383-421),
// and the port told the stream as allocated (OnVideoStreamAllocated).
func (a *AvStream) videoStreamAllocate(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.VideoStreamAllocateRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: VideoStreamAllocate payload %T", fields)
	}
	if !a.optionalFieldsMatch(req.WatermarkEnabled, req.OsdEnabled) {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: WatermarkEnabled or OSDEnabled does not match the features")
	}
	constraint := func(what string) error {
		return spec.Errorf(contract.StatusConstraintError, "CameraAvStreamManagement: VideoStreamAllocate %s", what)
	}
	switch {
	case !liveStreamUsage(req.StreamUsage):
		return nil, constraint("StreamUsage")
	case req.VideoCodec > csdef.VideoCodecAv1:
		return nil, constraint("VideoCodec")
	case req.MinFrameRate < 1 || req.MinFrameRate > req.MaxFrameRate:
		return nil, constraint("frame rates")
	case req.MinResolution.Width < 1 || req.MinResolution.Height < 1 || req.MaxResolution.Width < 1 || req.MaxResolution.Height < 1,
		req.MinResolution.Width > req.MaxResolution.Width || req.MinResolution.Height > req.MaxResolution.Height:
		return nil, constraint("resolutions")
	case req.MinBitRate < 1 || req.MinBitRate > req.MaxBitRate:
		return nil, constraint("bit rates")
	case req.KeyFrameInterval > 65500: // kMaxKeyFrameIntervalMaxValue
		return nil, constraint("KeyFrameInterval")
	}
	if !a.prioritised(req.StreamUsage) {
		return nil, spec.Errorf(contract.StatusInvalidInState, "CameraAvStreamManagement: StreamUsage %d is not in StreamUsagePriorities", req.StreamUsage)
	}
	args := csdef.VideoStreamStruct{
		StreamUsage: req.StreamUsage, VideoCodec: req.VideoCodec,
		MinFrameRate: req.MinFrameRate, MaxFrameRate: req.MaxFrameRate,
		MinResolution: req.MinResolution, MaxResolution: req.MaxResolution,
		MinBitRate: req.MinBitRate, MaxBitRate: req.MaxBitRate,
		KeyFrameInterval: req.KeyFrameInterval,
		WatermarkEnabled: cloneBool(req.WatermarkEnabled), OsdEnabled: cloneBool(req.OsdEnabled),
	}
	id, err := a.video.VideoStreamAllocate(ctx, args)
	if err != nil {
		return nil, portError("VideoStreamAllocate", err)
	}
	action, stream, fresh := csdef.StreamNewAllocation, args.Clone(), false
	if err := a.commandChange(ctx, func(next *avStreamState) []datatype.AttributeID {
		i := slices.IndexFunc(next.videos, func(s csdef.VideoStreamStruct) bool { return s.VideoStreamId == id })
		if i < 0 {
			fresh = true
			stream.VideoStreamId = id
			next.videos = append(next.videos, stream.Clone())
			return []datatype.AttributeID{csdef.AttrAllocatedVideoStreams}
		}
		changed := narrowVideoStream(&next.videos[i], args)
		action, stream = csdef.StreamReuse, next.videos[i].Clone()
		if !changed {
			return nil
		}
		action = csdef.StreamModification
		return []datatype.AttributeID{csdef.AttrAllocatedVideoStreams}
	}); err != nil {
		if fresh {
			return nil, undoAtPort(err, func() error { return a.video.VideoStreamDeallocate(ctx, id) })
		}
		return nil, err
	}
	a.video.VideoStreamAllocated(ctx, stream, action)
	return csdef.VideoStreamAllocateResponse{VideoStreamId: id}, nil
}

// narrowVideoStream narrows s to the intersection of its ranges and r's and
// reports a change. Mirrors chip UpdateVideoStreamRangeParams
// (CameraAVStreamManagementCluster.cpp:383-421).
func narrowVideoStream(s *csdef.VideoStreamStruct, r csdef.VideoStreamStruct) bool {
	before := *s
	s.MinFrameRate = max(s.MinFrameRate, r.MinFrameRate)
	s.MaxFrameRate = min(s.MaxFrameRate, r.MaxFrameRate)
	s.MinResolution.Width = max(s.MinResolution.Width, r.MinResolution.Width)
	s.MinResolution.Height = max(s.MinResolution.Height, r.MinResolution.Height)
	s.MaxResolution.Width = min(s.MaxResolution.Width, r.MaxResolution.Width)
	s.MaxResolution.Height = min(s.MaxResolution.Height, r.MaxResolution.Height)
	s.MinBitRate = max(s.MinBitRate, r.MinBitRate)
	s.MaxBitRate = min(s.MaxBitRate, r.MaxBitRate)
	return before.MinFrameRate != s.MinFrameRate || before.MaxFrameRate != s.MaxFrameRate ||
		before.MinResolution != s.MinResolution || before.MaxResolution != s.MaxResolution ||
		before.MinBitRate != s.MinBitRate || before.MaxBitRate != s.MaxBitRate
}

// modifyFields is chip's check of a Modify request: a given WatermarkEnabled
// needs WMARK and a given OSDEnabled OSD, and one of them is given, each
// INVALID_COMMAND otherwise (CameraAVStreamManagementCluster.cpp:2303-2330,
// :2613-2641).
func (a *AvStream) modifyFields(watermark, osd *bool) error {
	switch {
	case watermark != nil && !a.HasFeature(csdef.FeatureWatermark):
		return spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: WatermarkEnabled without WMARK")
	case osd != nil && !a.HasFeature(csdef.FeatureOnScreenDisplay):
		return spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: OSDEnabled without OSD")
	case watermark == nil && osd == nil:
		return spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: neither WatermarkEnabled nor OSDEnabled")
	}
	return nil
}

// checkStream is chip's ValidateStreamForModifyOrDeallocateImpl for the
// video and audio streams (CameraAVStreamManagementCluster.h:833-861): an
// unknown stream is NOT_FOUND, one in use cannot be deallocated
// (INVALID_IN_STATE), an Internal stream is the device's
// (DYNAMIC_CONSTRAINT_ERROR).
func checkStream(kind string, found bool, refCount uint8, usage csdef.StreamUsageEnum, deallocate bool, id uint16) error {
	switch {
	case !found:
		return spec.Errorf(contract.StatusNotFound, "CameraAvStreamManagement: %s stream %d not found", kind, id)
	case deallocate && refCount > 0:
		return spec.Errorf(contract.StatusInvalidInState, "CameraAvStreamManagement: %s stream %d still in use", kind, id)
	case usage == csdef.StreamUsageInternal:
		return spec.Errorf(contract.StatusDynamicConstraintError, "CameraAvStreamManagement: %s stream %d is Internal", kind, id)
	}
	return nil
}

func (a *AvStream) checkVideoStream(id uint16, deallocate bool) error {
	a.mu.Lock()
	i := slices.IndexFunc(a.videos, func(s csdef.VideoStreamStruct) bool { return s.VideoStreamId == id })
	var s csdef.VideoStreamStruct
	if i >= 0 {
		s = a.videos[i]
	}
	a.mu.Unlock()
	return checkStream("video", i >= 0, s.ReferenceCount, s.StreamUsage, deallocate, id)
}

// videoStreamModify carries out VideoStreamModify. Mirrors chip
// HandleVideoStreamModify (CameraAVStreamManagementCluster.cpp:2297-2347) and
// ModifyVideoStream (:1075-1101).
func (a *AvStream) videoStreamModify(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.VideoStreamModifyRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: VideoStreamModify payload %T", fields)
	}
	if err := a.modifyFields(req.WatermarkEnabled, req.OsdEnabled); err != nil {
		return nil, err
	}
	if err := a.checkVideoStream(req.VideoStreamId, false); err != nil {
		return nil, err
	}
	if err := a.video.VideoStreamModify(ctx, req.VideoStreamId, req.WatermarkEnabled, req.OsdEnabled); err != nil {
		return nil, portError("VideoStreamModify", err)
	}
	return nil, a.commandChange(ctx, func(next *avStreamState) []datatype.AttributeID {
		i := slices.IndexFunc(next.videos, func(s csdef.VideoStreamStruct) bool { return s.VideoStreamId == req.VideoStreamId })
		if i < 0 || !applyModify(&next.videos[i].WatermarkEnabled, &next.videos[i].OsdEnabled, req.WatermarkEnabled, req.OsdEnabled) {
			return nil
		}
		return []datatype.AttributeID{csdef.AttrAllocatedVideoStreams}
	})
}

// applyModify sets the given flags and reports a change (chip
// ModifyVideoStream and ModifySnapshotStream,
// CameraAVStreamManagementCluster.cpp:1075-1129).
func applyModify(watermark, osd **bool, newWatermark, newOSD *bool) bool {
	changed := false
	if newWatermark != nil {
		changed = *watermark == nil || **watermark != *newWatermark
		*watermark = cloneBool(newWatermark)
	}
	if newOSD != nil {
		changed = changed || *osd == nil || **osd != *newOSD
		*osd = cloneBool(newOSD)
	}
	return changed
}

func cloneBool(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

// videoStreamDeallocate carries out VideoStreamDeallocate. Mirrors chip
// HandleVideoStreamDeallocate
// (CameraAVStreamManagementCluster.cpp:2350-2369).
func (a *AvStream) videoStreamDeallocate(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.VideoStreamDeallocateRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: VideoStreamDeallocate payload %T", fields)
	}
	if err := a.checkVideoStream(req.VideoStreamId, true); err != nil {
		return nil, err
	}
	done, err := a.leave(streamKey{csdef.AttrAllocatedVideoStreams, req.VideoStreamId})
	if err != nil {
		return nil, err
	}
	defer done()
	if err := a.video.VideoStreamDeallocate(ctx, req.VideoStreamId); err != nil {
		return nil, portError("VideoStreamDeallocate", err)
	}
	return nil, a.commandChange(ctx, func(next *avStreamState) []datatype.AttributeID {
		next.videos = slices.DeleteFunc(next.videos, func(s csdef.VideoStreamStruct) bool { return s.VideoStreamId == req.VideoStreamId })
		return []datatype.AttributeID{csdef.AttrAllocatedVideoStreams}
	})
}

// audioStreamAllocate carries out AudioStreamAllocate. Mirrors chip
// HandleAudioStreamAllocate (CameraAVStreamManagementCluster.cpp:2372-2451):
// a reused id leaves its stream as it is.
func (a *AvStream) audioStreamAllocate(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.AudioStreamAllocateRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: AudioStreamAllocate payload %T", fields)
	}
	constraint := func(what string) error {
		return spec.Errorf(contract.StatusConstraintError, "CameraAvStreamManagement: AudioStreamAllocate %s", what)
	}
	switch {
	case !liveStreamUsage(req.StreamUsage):
		return nil, constraint("StreamUsage")
	case req.AudioCodec > csdef.AudioCodecAacLc:
		return nil, constraint("AudioCodec")
	case req.ChannelCount < 1 || req.ChannelCount > 8: // kMaxChannelCount
		return nil, constraint("ChannelCount")
	case req.SampleRate == 0:
		return nil, constraint("SampleRate")
	case req.BitRate == 0:
		return nil, constraint("BitRate")
	case req.BitDepth != 8 && req.BitDepth != 16 && req.BitDepth != 24 && req.BitDepth != 32:
		return nil, constraint("BitDepth")
	}
	if !a.prioritised(req.StreamUsage) {
		return nil, spec.Errorf(contract.StatusInvalidInState, "CameraAvStreamManagement: StreamUsage %d is not in StreamUsagePriorities", req.StreamUsage)
	}
	args := csdef.AudioStreamStruct{
		StreamUsage: req.StreamUsage, AudioCodec: req.AudioCodec, ChannelCount: req.ChannelCount,
		SampleRate: req.SampleRate, BitRate: req.BitRate, BitDepth: req.BitDepth,
	}
	id, err := a.audio.AudioStreamAllocate(ctx, args)
	if err != nil {
		return nil, portError("AudioStreamAllocate", err)
	}
	if err := a.commandChange(ctx, func(next *avStreamState) []datatype.AttributeID {
		if slices.ContainsFunc(next.audios, func(s csdef.AudioStreamStruct) bool { return s.AudioStreamId == id }) {
			return nil
		}
		args.AudioStreamId = id
		next.audios = append(next.audios, args)
		return []datatype.AttributeID{csdef.AttrAllocatedAudioStreams}
	}); err != nil {
		// Only a new stream reaches the commit: a held one changes nothing.
		return nil, undoAtPort(err, func() error { return a.audio.AudioStreamDeallocate(ctx, id) })
	}
	return csdef.AudioStreamAllocateResponse{AudioStreamId: id}, nil
}

// audioStreamDeallocate carries out AudioStreamDeallocate. Mirrors chip
// HandleAudioStreamDeallocate
// (CameraAVStreamManagementCluster.cpp:2454-2474).
func (a *AvStream) audioStreamDeallocate(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.AudioStreamDeallocateRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: AudioStreamDeallocate payload %T", fields)
	}
	a.mu.Lock()
	i := slices.IndexFunc(a.audios, func(s csdef.AudioStreamStruct) bool { return s.AudioStreamId == req.AudioStreamId })
	var s csdef.AudioStreamStruct
	if i >= 0 {
		s = a.audios[i]
	}
	a.mu.Unlock()
	if err := checkStream("audio", i >= 0, s.ReferenceCount, s.StreamUsage, true, req.AudioStreamId); err != nil {
		return nil, err
	}
	done, err := a.leave(streamKey{csdef.AttrAllocatedAudioStreams, req.AudioStreamId})
	if err != nil {
		return nil, err
	}
	defer done()
	if err := a.audio.AudioStreamDeallocate(ctx, req.AudioStreamId); err != nil {
		return nil, portError("AudioStreamDeallocate", err)
	}
	return nil, a.commandChange(ctx, func(next *avStreamState) []datatype.AttributeID {
		next.audios = slices.DeleteFunc(next.audios, func(s csdef.AudioStreamStruct) bool { return s.AudioStreamId == req.AudioStreamId })
		return []datatype.AttributeID{csdef.AttrAllocatedAudioStreams}
	})
}

// matchingSnapshotCapability is the first SnapshotCapabilities entry of the
// codec whose frame rate reaches frameRate and whose resolution lies within
// [minRes, maxRes] (chip CameraAVStreamManagementCluster.cpp:2535-2541,
// CameraAVStreamManagementCluster.h:871-878).
func matchingSnapshotCapability(caps []csdef.SnapshotCapabilitiesStruct, codec csdef.ImageCodecEnum, frameRate uint16, minRes, maxRes csdef.VideoResolutionStruct) (csdef.SnapshotCapabilitiesStruct, bool) {
	for _, c := range caps {
		if c.ImageCodec == codec && c.MaxFrameRate >= frameRate &&
			c.Resolution.Width >= minRes.Width && c.Resolution.Height >= minRes.Height &&
			c.Resolution.Width <= maxRes.Width && c.Resolution.Height <= maxRes.Height {
			return c, true
		}
	}
	return csdef.SnapshotCapabilitiesStruct{}, false
}

// snapshotStreamAllocate carries out SnapshotStreamAllocate. Mirrors chip
// HandleSnapshotStreamAllocate
// (CameraAVStreamManagementCluster.cpp:2477-2603): the request's checks, the
// matching capability (DYNAMIC_CONSTRAINT_ERROR without one), which sets
// EncodedPixels and HardwareEncoder, the port's allocation, then the new
// stream added or the reused one's resolution range narrowed
// (UpdateSnapshotStreamRangeParams, :494-527).
func (a *AvStream) snapshotStreamAllocate(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.SnapshotStreamAllocateRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: SnapshotStreamAllocate payload %T", fields)
	}
	if !a.optionalFieldsMatch(req.WatermarkEnabled, req.OsdEnabled) {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: WatermarkEnabled or OSDEnabled does not match the features")
	}
	constraint := func(what string) error {
		return spec.Errorf(contract.StatusConstraintError, "CameraAvStreamManagement: SnapshotStreamAllocate %s", what)
	}
	switch {
	case req.ImageCodec > csdef.ImageCodecHeic:
		return nil, constraint("ImageCodec")
	case req.MaxFrameRate == 0:
		return nil, constraint("MaxFrameRate")
	case req.MinResolution.Width < 1 || req.MinResolution.Height < 1 || req.MaxResolution.Width < 1 || req.MaxResolution.Height < 1,
		req.MinResolution.Width > req.MaxResolution.Width || req.MinResolution.Height > req.MaxResolution.Height:
		return nil, constraint("resolutions")
	case req.Quality < 1 || req.Quality > 100: // kMaxImageQualityMetric
		return nil, constraint("Quality")
	}
	capability, ok := matchingSnapshotCapability(a.snapshotCapabilities(), req.ImageCodec, req.MaxFrameRate, req.MinResolution, req.MaxResolution)
	if !ok {
		return nil, spec.Errorf(contract.StatusDynamicConstraintError, "CameraAvStreamManagement: no SnapshotCapabilities entry matches the request")
	}
	args := csdef.SnapshotStreamStruct{
		ImageCodec: req.ImageCodec, FrameRate: req.MaxFrameRate,
		MinResolution: req.MinResolution, MaxResolution: req.MaxResolution, Quality: req.Quality,
		EncodedPixels:    capability.RequiresEncodedPixels,
		WatermarkEnabled: cloneBool(req.WatermarkEnabled), OsdEnabled: cloneBool(req.OsdEnabled),
	}
	if capability.RequiresEncodedPixels && capability.RequiresHardwareEncoder != nil {
		args.HardwareEncoder = *capability.RequiresHardwareEncoder
	}
	id, err := a.snapshot.SnapshotStreamAllocate(ctx, args)
	if err != nil {
		return nil, portError("SnapshotStreamAllocate", err)
	}
	fresh := false
	if err := a.commandChange(ctx, func(next *avStreamState) []datatype.AttributeID {
		if i := slices.IndexFunc(next.snapshots, func(s csdef.SnapshotStreamStruct) bool { return s.SnapshotStreamId == id }); i < 0 {
			fresh = true
			args.SnapshotStreamId = id
			next.snapshots = append(next.snapshots, args.Clone())
		} else if !narrowSnapshotStream(&next.snapshots[i], args) {
			return nil
		}
		return []datatype.AttributeID{csdef.AttrAllocatedSnapshotStreams}
	}); err != nil {
		if fresh {
			return nil, undoAtPort(err, func() error { return a.snapshot.SnapshotStreamDeallocate(ctx, id) })
		}
		return nil, err
	}
	return csdef.SnapshotStreamAllocateResponse{SnapshotStreamId: id}, nil
}

// narrowSnapshotStream narrows s's resolution range to the intersection with
// r's and reports a change. Mirrors chip UpdateSnapshotStreamRangeParams
// (CameraAVStreamManagementCluster.cpp:494-527).
func narrowSnapshotStream(s *csdef.SnapshotStreamStruct, r csdef.SnapshotStreamStruct) bool {
	before := *s
	s.MinResolution.Width = max(s.MinResolution.Width, r.MinResolution.Width)
	s.MinResolution.Height = max(s.MinResolution.Height, r.MinResolution.Height)
	s.MaxResolution.Width = min(s.MaxResolution.Width, r.MaxResolution.Width)
	s.MaxResolution.Height = min(s.MaxResolution.Height, r.MaxResolution.Height)
	return before.MinResolution != s.MinResolution || before.MaxResolution != s.MaxResolution
}

// checkSnapshotStream is chip's ValidateStreamForModifyOrDeallocateImpl
// for a snapshot stream (CameraAVStreamManagementCluster.h:833-899): an
// unknown stream is NOT_FOUND, one in use cannot be deallocated; a
// Modify needs a capability that matches the stream and does not name it
// as based on a video stream (RequiresHardwareEncoder false), each
// INVALID_IN_STATE otherwise.
func (a *AvStream) checkSnapshotStream(id uint16, deallocate bool) error {
	a.mu.Lock()
	i := slices.IndexFunc(a.snapshots, func(s csdef.SnapshotStreamStruct) bool { return s.SnapshotStreamId == id })
	var s csdef.SnapshotStreamStruct
	if i >= 0 {
		s = a.snapshots[i]
	}
	a.mu.Unlock()
	switch {
	case i < 0:
		return spec.Errorf(contract.StatusNotFound, "CameraAvStreamManagement: snapshot stream %d not found", id)
	case deallocate && s.ReferenceCount > 0:
		return spec.Errorf(contract.StatusInvalidInState, "CameraAvStreamManagement: snapshot stream %d still in use", id)
	case deallocate:
		return nil
	}
	c, ok := matchingSnapshotCapability(a.snapshotCapabilities(), s.ImageCodec, s.FrameRate, s.MinResolution, s.MaxResolution)
	if !ok || c.RequiresHardwareEncoder != nil && !*c.RequiresHardwareEncoder {
		return spec.Errorf(contract.StatusInvalidInState, "CameraAvStreamManagement: snapshot stream %d is not modifiable", id)
	}
	return nil
}

// snapshotStreamModify carries out SnapshotStreamModify. Mirrors chip
// HandleSnapshotStreamModify (CameraAVStreamManagementCluster.cpp:2606-2657)
// and ModifySnapshotStream (:1103-1129).
func (a *AvStream) snapshotStreamModify(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.SnapshotStreamModifyRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: SnapshotStreamModify payload %T", fields)
	}
	if err := a.modifyFields(req.WatermarkEnabled, req.OsdEnabled); err != nil {
		return nil, err
	}
	if err := a.checkSnapshotStream(req.SnapshotStreamId, false); err != nil {
		return nil, err
	}
	if err := a.snapshot.SnapshotStreamModify(ctx, req.SnapshotStreamId, req.WatermarkEnabled, req.OsdEnabled); err != nil {
		return nil, portError("SnapshotStreamModify", err)
	}
	return nil, a.commandChange(ctx, func(next *avStreamState) []datatype.AttributeID {
		i := slices.IndexFunc(next.snapshots, func(s csdef.SnapshotStreamStruct) bool { return s.SnapshotStreamId == req.SnapshotStreamId })
		if i < 0 || !applyModify(&next.snapshots[i].WatermarkEnabled, &next.snapshots[i].OsdEnabled, req.WatermarkEnabled, req.OsdEnabled) {
			return nil
		}
		return []datatype.AttributeID{csdef.AttrAllocatedSnapshotStreams}
	})
}

// snapshotStreamDeallocate carries out SnapshotStreamDeallocate. Mirrors chip
// HandleSnapshotStreamDeallocate
// (CameraAVStreamManagementCluster.cpp:2659-2679).
func (a *AvStream) snapshotStreamDeallocate(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.SnapshotStreamDeallocateRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: SnapshotStreamDeallocate payload %T", fields)
	}
	if err := a.checkSnapshotStream(req.SnapshotStreamId, true); err != nil {
		return nil, err
	}
	done, err := a.leave(streamKey{csdef.AttrAllocatedSnapshotStreams, req.SnapshotStreamId})
	if err != nil {
		return nil, err
	}
	defer done()
	if err := a.snapshot.SnapshotStreamDeallocate(ctx, req.SnapshotStreamId); err != nil {
		return nil, portError("SnapshotStreamDeallocate", err)
	}
	return nil, a.commandChange(ctx, func(next *avStreamState) []datatype.AttributeID {
		next.snapshots = slices.DeleteFunc(next.snapshots, func(s csdef.SnapshotStreamStruct) bool { return s.SnapshotStreamId == req.SnapshotStreamId })
		return []datatype.AttributeID{csdef.AttrAllocatedSnapshotStreams}
	})
}

// setStreamPriorities carries out SetStreamPriorities. Mirrors chip
// HandleSetStreamPriorities (CameraAVStreamManagementCluster.cpp:2682-2726):
// no stream may be allocated (INVALID_IN_STATE); an unknown usage is
// INVALID_COMMAND, one outside SupportedStreamUsages
// DYNAMIC_CONSTRAINT_ERROR, a repeated one ALREADY_EXISTS.
func (a *AvStream) setStreamPriorities(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.SetStreamPrioritiesRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: SetStreamPriorities payload %T", fields)
	}
	a.mu.Lock()
	allocated := len(a.videos) > 0 || len(a.audios) > 0 || len(a.snapshots) > 0
	a.mu.Unlock()
	if allocated {
		return nil, spec.Errorf(contract.StatusInvalidInState, "CameraAvStreamManagement: streams are allocated")
	}
	supported := a.supportedStreamUsages()
	for _, u := range req.StreamPriorities {
		if u > csdef.StreamUsageLiveView {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: unknown StreamUsage %d", u)
		}
		if !slices.Contains(supported, u) {
			return nil, spec.Errorf(contract.StatusDynamicConstraintError, "CameraAvStreamManagement: StreamUsage %d is not supported", u)
		}
	}
	seen := map[csdef.StreamUsageEnum]bool{}
	for _, u := range req.StreamPriorities { // StreamPrioritiesHasDuplicates
		if seen[u] {
			return nil, spec.Errorf(contract.StatusAlreadyExists, "CameraAvStreamManagement: StreamUsage %d is repeated", u)
		}
		seen[u] = true
	}
	return nil, a.commandChange(ctx, func(next *avStreamState) []datatype.AttributeID {
		next.priorities = slices.Clone(req.StreamPriorities)
		return []datatype.AttributeID{csdef.AttrStreamUsagePriorities}
	})
}

// captureSnapshot carries out CaptureSnapshot. Mirrors chip
// HandleCaptureSnapshot (CameraAVStreamManagementCluster.cpp:2729-2781): a
// snapshot stream must exist, and the named one (NOT_FOUND); the resolution
// is at least 1x1 (CONSTRAINT_ERROR); neither privacy mode may be on
// (INVALID_IN_STATE); an image larger than the bound is RESOURCE_EXHAUSTED.
func (a *AvStream) captureSnapshot(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[csdef.CaptureSnapshotRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CameraAvStreamManagement: CaptureSnapshot payload %T", fields)
	}
	a.mu.Lock()
	none := len(a.snapshots) == 0
	known := !req.SnapshotStreamId.Null && slices.ContainsFunc(a.snapshots, func(s csdef.SnapshotStreamStruct) bool { return s.SnapshotStreamId == req.SnapshotStreamId.Value })
	a.mu.Unlock()
	if none {
		return nil, spec.Errorf(contract.StatusNotFound, "CameraAvStreamManagement: no snapshot stream is allocated")
	}
	if !req.SnapshotStreamId.Null && !known {
		return nil, spec.Errorf(contract.StatusNotFound, "CameraAvStreamManagement: snapshot stream %d not found", req.SnapshotStreamId.Value)
	}
	if req.RequestedResolution.Width < 1 || req.RequestedResolution.Height < 1 {
		return nil, spec.Errorf(contract.StatusConstraintError, "CameraAvStreamManagement: RequestedResolution %dx%d", req.RequestedResolution.Width, req.RequestedResolution.Height)
	}
	if stored[bool](a, csdef.AttrSoftLivestreamPrivacyModeEnabled) || stored[bool](a, csdef.AttrHardPrivacyModeOn) {
		return nil, spec.Errorf(contract.StatusInvalidInState, "CameraAvStreamManagement: a privacy mode is on")
	}
	var streamID *uint16
	if !req.SnapshotStreamId.Null {
		id := req.SnapshotStreamId.Value
		streamID = &id
	}
	image, err := a.capture.CaptureSnapshot(ctx, streamID, req.RequestedResolution)
	if err != nil {
		return nil, portError("CaptureSnapshot", err)
	}
	if len(image.Data) > a.maxImage {
		return nil, spec.Errorf(contract.StatusResourceExhausted, "CameraAvStreamManagement: image of %d bytes exceeds %d", len(image.Data), a.maxImage)
	}
	return image, nil
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (a *AvStream) MatterDataVersion() datatype.DataVersion { return a.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets the change\'s context
// without its cancellation.
func (a *AvStream) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return a.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (a *AvStream) SettleChanges(ctx context.Context) { a.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (a *AvStream) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return a.srv.MatterRead(ctx, attrID)
}

// MatterWrite applies a controller's write: the definition's checks, then
// the Viewport rule.
//
// It names the attributes the generated server's write changed.
func (a *AvStream) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return a.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches an accepted command; a host's handler runs in
// its place ([specserver.SelfHeld.Handle]).
func (a *AvStream) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &a.SelfHeld, cmdID, fields)
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] AvStream wraps, whose lifecycle a type assertion on AvStream
// would not otherwise find.
func (a *AvStream) MatterStart(ctx context.Context) error { return a.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] AvStream wraps, so its quieter attributes' timers end
// with the server.
func (a *AvStream) MatterClose(ctx context.Context) error { return a.srv.MatterClose(ctx) }
