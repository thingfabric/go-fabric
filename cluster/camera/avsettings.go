// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"

	"thingfabric.dev/go-fabric/cluster/spec"
	avdef "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementLogic.cpp: the commands;
//   - src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementLogic.h: the rules cited below;
//   - src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementConstants.h: the limits.

// The limits and defaults of chip's
// CameraAvSettingsUserLevelManagementConstants.h:31-46 — the definition's
// constraints of PanMin, PanMax, TiltMin, TiltMax and ZoomMax too.
const (
	PanMinMinValue  int16 = -180
	PanMinMaxValue  int16 = 0
	PanMaxMinValue  int16 = 1
	PanMaxMaxValue  int16 = 180
	TiltMinMinValue int16 = -180
	TiltMinMaxValue int16 = 0
	TiltMaxMinValue int16 = 1
	TiltMaxMaxValue int16 = 180
	ZoomMinValue    uint8 = 1
	ZoomMaxMinValue uint8 = 2
	ZoomMaxMaxValue uint8 = 100

	DefaultPan  int16 = 0
	DefaultTilt int16 = 0
	DefaultZoom uint8 = 1

	// DefaultMaxPresets is chip's mMaxPresets default
	// (CameraAvSettingsUserLevelManagementLogic.h, `mMaxPresets = 5`).
	DefaultMaxPresets uint8 = 5
)

// Configuration errors.
var (
	// ErrAvSettingsConfig reports a configuration the cluster's model or
	// chip's start-up refuses.
	ErrAvSettingsConfig = errors.New("camera: CameraAvSettingsUserLevelManagement configuration outside the cluster's model")
	// ErrNoMechanicalPTZ: MPAN, MTILT or MZOOM without a MechanicalPTZ, or
	// MPRESETS with one that is no MechanicalPresets.
	ErrNoMechanicalPTZ = errors.New("camera: the mechanical features need a MechanicalPTZ (MPRESETS a MechanicalPresets)")
	// ErrNoDigitalPTZ: DPTZ without a DigitalPTZ.
	ErrNoDigitalPTZ = errors.New("camera: DPTZ needs a DigitalPTZ")
)

// AvSettingsConfig carries the construction parameters of an [AvSettings].
// The limits, the position, the presets and the streams are the values the
// host persisted; a nil limit starts at chip's default (the widest range,
// CameraAvSettingsUserLevelManagementLogic.h).
type AvSettingsConfig struct {
	Features avdef.Feature
	// MaxPresets is fixed (MPRESETS); 0 is [DefaultMaxPresets].
	MaxPresets uint8
	PanMin     *int16
	PanMax     *int16
	TiltMin    *int16
	TiltMax    *int16
	ZoomMax    *uint8
	// MptzPosition is the persisted position; nil starts at pan 0, tilt
	// 0, zoom 1, each with its feature (chip LoadPersistentAttributes,
	// CameraAvSettingsUserLevelManagementLogic.cpp:686-693).
	MptzPosition *avdef.MPTZStruct
	// MptzPresets are the persisted presets (MPRESETS).
	MptzPresets []avdef.MPTZPresetStruct
	// DptzStreams are the persisted streams (DPTZ).
	DptzStreams []avdef.DPTZStruct
	// Mechanical moves the camera; MPAN, MTILT and MZOOM require it, and
	// MPRESETS requires it to be a [avdef.MechanicalPresets].
	Mechanical avdef.MechanicalPTZ
	// Digital changes the streams' viewports; DPTZ requires it.
	Digital avdef.DigitalPTZ
}

// AvSettings implements [contract.ClusterServer] for
// CameraAvSettingsUserLevelManagement: chip's server logic over the
// generated server — the feature-gated MPTZ commands, which validate a
// target against the limits and hand it to the [avdef.MechanicalPTZ], the
// MovementState of a movement the host reports complete
// ([AvSettings.PhysicalMovementComplete]), the presets, and the DPTZ
// streams the host announces as it allocates them
// ([AvSettings.AddMoveCapableVideoStream]). The rules are connectedhomeip's
// CameraAvSettingsUserLevelManagementLogic.cpp at 043d5633 (matter.js's
// server is the generated behaviour).
type AvSettings struct {
	*specserver.Elements
	specserver.SelfHeld

	srv     *specserver.Server
	mech    avdef.MechanicalPTZ
	presets avdef.MechanicalPresets
	digital avdef.DigitalPTZ

	// op serialises the commands from their checks through the port to
	// their commit ([serial]); pub serialises each change of the state
	// with its publication ([AvSettings.change]); mu guards the state
	// below.
	// Nothing is told under op or pub (reentry): each change is told
	// after both are released ([begin], [holdOp]).
	op                     sync.Mutex
	pub                    sync.Mutex
	mu                     sync.Mutex
	maxPresets             uint8
	panMin, panMax         int16
	tiltMin, tiltMax       int16
	zoomMax                uint8
	position               avdef.MPTZStruct
	movement               avdef.PhysicalMovementEnum
	targetPan, targetTilt  *int16
	targetZoom             *uint8
	mptzPresets            []avdef.MPTZPresetStruct
	dptzStreams            []avdef.DPTZStruct
	currentPresetID        uint8
	mechanical, hasPresets bool
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*AvSettings)(nil)
	_ contract.ClusterDataVersion      = (*AvSettings)(nil)
	_ contract.AttributeChangeNotifier = (*AvSettings)(nil)
	_ specserver.AttributeSetter       = (*AvSettings)(nil)
	_ specserver.CommandRegistrar      = (*AvSettings)(nil)
)

const mechanicalFeatures = avdef.FeatureMechanicalPan | avdef.FeatureMechanicalTilt | avdef.FeatureMechanicalZoom

// NewAvSettings builds a CameraAvSettingsUserLevelManagement server. At
// least one of MPAN, MTILT, MZOOM and DPTZ is required (chip Startup,
// CameraAvSettingsUserLevelManagementLogic.cpp:57-64); the accepted
// commands follow the features (:83-106), DPTZRelativeMove with DPTZ.
func NewAvSettings(cfg AvSettingsConfig) (*AvSettings, error) {
	if cfg.Features&(mechanicalFeatures|avdef.FeatureDigitalPtz) == 0 {
		return nil, fmt.Errorf("%w: none of MPAN, MTILT, MZOOM and DPTZ", ErrAvSettingsConfig)
	}
	a := &AvSettings{
		mech: cfg.Mechanical, digital: cfg.Digital,
		maxPresets: cfg.MaxPresets,
		panMin:     PanMinMinValue, panMax: PanMaxMaxValue,
		tiltMin: TiltMinMinValue, tiltMax: TiltMaxMaxValue,
		zoomMax:         ZoomMaxMaxValue,
		currentPresetID: 1,
		mechanical:      cfg.Features&mechanicalFeatures != 0,
		hasPresets:      cfg.Features&avdef.FeatureMechanicalPresets != 0,
	}
	if a.mechanical && a.mech == nil {
		return nil, ErrNoMechanicalPTZ
	}
	if a.hasPresets {
		p, ok := a.mech.(avdef.MechanicalPresets)
		if !ok {
			return nil, ErrNoMechanicalPTZ
		}
		a.presets = p
	}
	if cfg.Features&avdef.FeatureDigitalPtz != 0 && a.digital == nil {
		return nil, ErrNoDigitalPTZ
	}
	if a.maxPresets == 0 {
		a.maxPresets = DefaultMaxPresets
	}
	setIf(&a.panMin, cfg.PanMin)
	setIf(&a.panMax, cfg.PanMax)
	setIf(&a.tiltMin, cfg.TiltMin)
	setIf(&a.tiltMax, cfg.TiltMax)
	setIf(&a.zoomMax, cfg.ZoomMax)

	opts := specserver.Selection{Features: uint32(cfg.Features)}
	if cfg.Features&avdef.FeatureDigitalPtz != 0 {
		opts.Commands = append(opts.Commands, avdef.CmdDptzRelativeMove)
	}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		avdef.CmdMptzSetPosition:  serial(&a.op, a.mptzSetPosition),
		avdef.CmdMptzRelativeMove: serial(&a.op, a.mptzRelativeMove),
		avdef.CmdMptzMoveToPreset: serial(&a.op, a.mptzMoveToPreset),
		avdef.CmdMptzSavePreset:   serial(&a.op, a.mptzSavePreset),
		avdef.CmdMptzRemovePreset: serial(&a.op, a.mptzRemovePreset),
		avdef.CmdDptzSetViewport:  serial(&a.op, a.dptzSetViewport),
		avdef.CmdDptzRelativeMove: serial(&a.op, a.dptzRelativeMove),
	}
	srv, err := specserver.New(avdef.Definition, opts, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAvSettingsConfig, err)
	}
	a.srv, a.Elements, a.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)

	// The persisted position, or the defaults (LoadPersistentAttributes,
	// CameraAvSettingsUserLevelManagementLogic.cpp:674-693).
	if cfg.MptzPosition != nil {
		a.position = cfg.MptzPosition.Clone()
	} else {
		a.setPosition(ptr(DefaultPan), ptr(DefaultTilt), ptr(DefaultZoom))
	}
	if len(cfg.MptzPresets) > int(a.maxPresets) {
		return nil, fmt.Errorf("%w: %d MPTZPresets, MaxPresets %d", ErrAvSettingsConfig, len(cfg.MptzPresets), a.maxPresets)
	}
	a.mptzPresets = deepcopy.Each(cfg.MptzPresets)
	a.dptzStreams = slices.Clone(cfg.DptzStreams)
	a.skipTakenPresetID()
	a.movement = avdef.PhysicalMovementIdle
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values(a.served(a.snapshot()))); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAvSettingsConfig, err)
	}
	return a, nil
}

func setIf[T any](dst, v *T) {
	if v != nil {
		*dst = *v
	}
}

func ptr[T any](v T) *T { return &v }

// snapshot is every attribute's value; the caller holds a.mu or owns a.
func (a *AvSettings) snapshot() map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		avdef.AttrMptzPosition:  a.position,
		avdef.AttrMaxPresets:    a.maxPresets,
		avdef.AttrMptzPresets:   spec.List[avdef.MPTZPresetStruct](nonNil(a.mptzPresets)),
		avdef.AttrDptzStreams:   spec.List[avdef.DPTZStruct](nonNil(a.dptzStreams)),
		avdef.AttrZoomMax:       a.zoomMax,
		avdef.AttrTiltMin:       a.tiltMin,
		avdef.AttrTiltMax:       a.tiltMax,
		avdef.AttrPanMin:        a.panMin,
		avdef.AttrPanMax:        a.panMax,
		avdef.AttrMovementState: a.movement,
	}
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return slices.Clone(s)
}

// served keeps the values of the attributes the instance serves.
func (a *AvSettings) served(values map[datatype.AttributeID]any) map[datatype.AttributeID]any {
	out := make(map[datatype.AttributeID]any, len(values))
	for id, v := range values {
		if a.Serves(id) {
			out[id] = v
		}
	}
	return out
}

// avSettingsState is the state a change edits, as [AvSettings.change]
// keeps a copy of it.
type avSettingsState struct {
	panMin, panMax, tiltMin, tiltMax int16
	zoomMax                          uint8
	position                         avdef.MPTZStruct
	movement                         avdef.PhysicalMovementEnum
	targetPan, targetTilt            *int16
	targetZoom                       *uint8
	mptzPresets                      []avdef.MPTZPresetStruct
	dptzStreams                      []avdef.DPTZStruct
	currentPresetID                  uint8
}

// saveLocked is a deep copy of the state; the caller holds a.mu.
func (a *AvSettings) saveLocked() avSettingsState {
	return avSettingsState{
		panMin: a.panMin, panMax: a.panMax, tiltMin: a.tiltMin, tiltMax: a.tiltMax, zoomMax: a.zoomMax,
		position: a.position.Clone(), movement: a.movement,
		targetPan: a.targetPan, targetTilt: a.targetTilt, targetZoom: a.targetZoom, // replaced, never written through
		mptzPresets: deepcopy.Each(a.mptzPresets), dptzStreams: slices.Clone(a.dptzStreams), currentPresetID: a.currentPresetID,
	}
}

// restoreLocked sets the state to st; the caller holds a.mu.
func (a *AvSettings) restoreLocked(st avSettingsState) {
	a.panMin, a.panMax, a.tiltMin, a.tiltMax, a.zoomMax = st.panMin, st.panMax, st.tiltMin, st.tiltMax, st.zoomMax
	a.position, a.movement = st.position, st.movement
	a.targetPan, a.targetTilt, a.targetZoom = st.targetPan, st.targetTilt, st.targetZoom
	a.mptzPresets, a.dptzStreams, a.currentPresetID = st.mptzPresets, st.dptzStreams, st.currentPresetID
}

// change runs edit on the state under a.mu; edit returns the attributes it
// changed. Their served values are published under ctx and the edited state kept —
// both under pub, so changes land in order — and a value the store
// refuses is neither: the state stays as it was and the error is
// returned, so the server never holds what its attributes do not (review
// II, R2-P6-err-1611, R2-P6-store-1608).
func (a *AvSettings) change(ctx context.Context, origin contract.Origin, edit func() []datatype.AttributeID) error {
	tx, tell := begin(ctx, a.srv)
	defer tell() // after pub's release, or op's: see begin
	a.pub.Lock()
	defer a.pub.Unlock()
	a.mu.Lock()
	before := a.saveLocked()
	ids := edit()
	if len(ids) == 0 {
		a.mu.Unlock()
		return nil
	}
	after, all := a.saveLocked(), a.snapshot()
	a.restoreLocked(before)
	a.mu.Unlock()
	values := make(map[datatype.AttributeID]any, len(ids))
	for _, id := range ids {
		values[id] = all[id]
	}
	if err := tx.SetAttributes(origin, specbase.Values(a.served(values))); err != nil {
		return fmt.Errorf("camera: CameraAvSettingsUserLevelManagement: %w", err)
	}
	a.mu.Lock()
	a.restoreLocked(after)
	a.mu.Unlock()
	return nil
}

// commandChange is [AvSettings.change] for a command: a refused value
// answers FAILURE.
func (a *AvSettings) commandChange(ctx context.Context, edit func() []datatype.AttributeID) error {
	if err := a.change(ctx, contract.OriginCommand, edit); err != nil {
		return commitError(err)
	}
	return nil
}

// setPosition sets the pan, tilt and zoom each value and its feature
// carry; nil leaves one as it is. Mirrors chip SetPan, SetTilt, SetZoom
// (CameraAvSettingsUserLevelManagementLogic.cpp:415-460).
func (a *AvSettings) setPosition(pan, tilt *int16, zoom *uint8) bool {
	changed := false
	if pan != nil && a.HasFeature(avdef.FeatureMechanicalPan) {
		a.position.Pan, changed = ptr(*pan), true
	}
	if tilt != nil && a.HasFeature(avdef.FeatureMechanicalTilt) {
		a.position.Tilt, changed = ptr(*tilt), true
	}
	if zoom != nil && a.HasFeature(avdef.FeatureMechanicalZoom) {
		a.position.Zoom, changed = ptr(*zoom), true
	}
	return changed
}

// SetPosition records a position the device reached by itself (a local
// change, chip's SetPan / SetTilt / SetZoom): each value with its feature
// is set, nil leaves one as it is. A value whose feature the camera does
// not serve changes nothing and is [specserver.ErrNotServed]; the error
// of the store is returned too.
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (a *AvSettings) SetPosition(ctx context.Context, pan, tilt *int16, zoom *uint8) error {
	ctx = hostcall.Enter(ctx)
	for _, v := range []struct {
		set     bool
		feature avdef.Feature
		name    string
	}{{pan != nil, avdef.FeatureMechanicalPan, "MPAN"}, {tilt != nil, avdef.FeatureMechanicalTilt, "MTILT"}, {zoom != nil, avdef.FeatureMechanicalZoom, "MZOOM"}} {
		if v.set && !a.HasFeature(v.feature) {
			return fmt.Errorf("%w: camera: a position without %s", specserver.ErrNotServed, v.name)
		}
	}
	return a.change(ctx, contract.OriginHostSet, func() []datatype.AttributeID {
		if a.setPosition(pan, tilt, zoom) {
			return []datatype.AttributeID{avdef.AttrMptzPosition}
		}
		return nil
	})
}

// Position returns MPTZPosition.
func (a *AvSettings) Position() avdef.MPTZStruct {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.position.Clone()
}

// MovementState returns MovementState.
func (a *AvSettings) MovementState() avdef.PhysicalMovementEnum {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.movement
}

// Presets returns MPTZPresets: a deep copy, which the caller may change.
func (a *AvSettings) Presets() []avdef.MPTZPresetStruct {
	a.mu.Lock()
	defer a.mu.Unlock()
	return deepcopy.Each(a.mptzPresets)
}

// Streams returns DPTZStreams.
func (a *AvSettings) Streams() []avdef.DPTZStruct {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.dptzStreams)
}

// NextPresetID is the preset id an MPTZSavePreset without one uses
// (chip's mCurrentPresetID).
func (a *AvSettings) NextPresetID() uint8 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.currentPresetID
}

// The DPTZ streams the host announces, chip's AddMoveCapableVideoStream …
// RemoveMoveCapableVideoStream (CameraAvSettingsUserLevelManagementLogic.cpp:
// 472-597): the streams that can move digitally, each with its viewport.

// AddMoveCapableVideoStream adds an allocated stream with its default
// viewport (CameraAvSettingsUserLevelManagementLogic.cpp:475-495). A viewport
// the schema refuses adds nothing and is the error. ctx is the host's,
// entered as [AvSettings.SetPosition] enters it.
func (a *AvSettings) AddMoveCapableVideoStream(ctx context.Context, videoStreamID uint16, viewport avdef.ViewportStruct) error {
	ctx = hostcall.Enter(ctx)
	return a.change(ctx, contract.OriginHostSet, func() []datatype.AttributeID {
		a.dptzStreams = append(a.dptzStreams, avdef.DPTZStruct{VideoStreamId: videoStreamID, Viewport: viewport})
		return []datatype.AttributeID{avdef.AttrDptzStreams}
	})
}

// UpdateMoveCapableVideoStream sets a known stream's viewport; an unknown
// stream changes nothing and is [ErrStreamNotFound]
// (CameraAvSettingsUserLevelManagementLogic.cpp:497-529), a viewport the
// schema refuses the store's error. ctx is the host's, entered as
// [AvSettings.SetPosition] enters it.
func (a *AvSettings) UpdateMoveCapableVideoStream(ctx context.Context, videoStreamID uint16, viewport avdef.ViewportStruct) error {
	ctx = hostcall.Enter(ctx)
	found, err := a.updateStreamFound(ctx, contract.OriginHostSet, videoStreamID, viewport)
	if err == nil && !found {
		return fmt.Errorf("%w: DPTZ stream %d", ErrStreamNotFound, videoStreamID)
	}
	return err
}

// updateStream sets a stream's viewport; an unknown stream changes nothing.
func (a *AvSettings) updateStream(ctx context.Context, origin contract.Origin, videoStreamID uint16, viewport avdef.ViewportStruct) error {
	_, err := a.updateStreamFound(ctx, origin, videoStreamID, viewport)
	return err
}

// updateStreamFound is [AvSettings.updateStream], reporting whether the
// stream was one of DPTZStreams when the edit ran — decided inside the
// edit, so a concurrent removal cannot slip between the look and the set.
func (a *AvSettings) updateStreamFound(ctx context.Context, origin contract.Origin, videoStreamID uint16, viewport avdef.ViewportStruct) (bool, error) {
	found := false
	err := a.change(ctx, origin, func() []datatype.AttributeID {
		i := slices.IndexFunc(a.dptzStreams, func(s avdef.DPTZStruct) bool { return s.VideoStreamId == videoStreamID })
		if i < 0 {
			return nil
		}
		found = true
		a.dptzStreams[i].Viewport = viewport
		return []datatype.AttributeID{avdef.AttrDptzStreams}
	})
	return found, err
}

// UpdateMoveCapableVideoStreams sets every stream's viewport, after the
// device's default viewport changed; without a stream nothing changes
// (CameraAvSettingsUserLevelManagementLogic.cpp:531-562). A viewport the
// schema refuses changes nothing and is the error. ctx is the host's, entered
// as [AvSettings.SetPosition] enters it.
func (a *AvSettings) UpdateMoveCapableVideoStreams(ctx context.Context, viewport avdef.ViewportStruct) error {
	ctx = hostcall.Enter(ctx)
	return a.change(ctx, contract.OriginHostSet, func() []datatype.AttributeID {
		if len(a.dptzStreams) == 0 {
			return nil
		}
		for i := range a.dptzStreams {
			a.dptzStreams[i].Viewport = viewport
		}
		return []datatype.AttributeID{avdef.AttrDptzStreams}
	})
}

// RemoveMoveCapableVideoStream removes a deallocated stream; an unknown one
// changes nothing and is [ErrStreamNotFound]
// (CameraAvSettingsUserLevelManagementLogic.cpp:564-586). ctx is the host's,
// entered as [AvSettings.SetPosition] enters it.
func (a *AvSettings) RemoveMoveCapableVideoStream(ctx context.Context, videoStreamID uint16) error {
	ctx = hostcall.Enter(ctx)
	found := true
	err := a.change(ctx, contract.OriginHostSet, func() []datatype.AttributeID {
		n := len(a.dptzStreams)
		a.dptzStreams = slices.DeleteFunc(a.dptzStreams, func(s avdef.DPTZStruct) bool { return s.VideoStreamId == videoStreamID })
		if len(a.dptzStreams) == n {
			found = false
			return nil
		}
		return []datatype.AttributeID{avdef.AttrDptzStreams}
	})
	if err == nil && !found {
		return fmt.Errorf("%w: DPTZ stream %d", ErrStreamNotFound, videoStreamID)
	}
	return err
}

// knownVideoStreamID reports a stream of DPTZStreams
// (CameraAvSettingsUserLevelManagementLogic.cpp:591-597).
func (a *AvSettings) knownVideoStreamID(id uint16) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.ContainsFunc(a.dptzStreams, func(s avdef.DPTZStruct) bool { return s.VideoStreamId == id })
}

// updatePresetID moves the id an MPTZSavePreset without one uses to the
// next free one after it, wrapping to 1; with every slot taken it stays.
// The caller holds a.mu or owns a. Mirrors chip UpdatePresetID
// (CameraAvSettingsUserLevelManagementLogic.cpp:599-635).
func (a *AvSettings) updatePresetID() {
	next := a.currentPresetID
	for {
		next = uint8(int(next)%int(a.maxPresets) + 1) //nolint:gosec // at most maxPresets, a uint8
		if next == a.currentPresetID {
			return
		}
		if !slices.ContainsFunc(a.mptzPresets, func(p avdef.MPTZPresetStruct) bool { return p.PresetId == next }) {
			a.currentPresetID = next
			return
		}
	}
}

// skipTakenPresetID moves the next preset id on when a preset the host
// restored holds it. chip starts at 1 whatever its storage holds
// (CameraAvSettingsUserLevelManagementLogic.h, `mCurrentPresetID = 1`), so an
// MPTZSavePreset without an id after a restart with preset 1 stored appends a
// second preset 1 (CameraAvSettingsUserLevelManagementLogic.cpp:1072,
// :1115-1120); here it takes the next free id. The caller holds a.mu or owns
// a.
func (a *AvSettings) skipTakenPresetID() {
	if slices.ContainsFunc(a.mptzPresets, func(p avdef.MPTZPresetStruct) bool { return p.PresetId == a.currentPresetID }) {
		a.updatePresetID()
	}
}

// PhysicalMovementComplete reports the end of the movement a command
// started: on success (nil) the target becomes MPTZPosition; either way
// MovementState returns to Idle. Mirrors chip OnPhysicalMovementComplete
// (CameraAvSettingsUserLevelManagementLogic.cpp:1273-1294): a completion
// is taken whatever MovementState is, and the target stays after it — a
// second completion moves MPTZPosition back to it — and nothing times a
// movement out: a host that never reports the completion leaves the MPTZ
// commands BUSY (review II, R2-P6-fsm-1614, kept as chip's). The error is
// the store's.
// ctx is the host's, entered as [AvSettings.SetPosition] enters it.
func (a *AvSettings) PhysicalMovementComplete(ctx context.Context, err error) error {
	ctx = hostcall.Enter(ctx)
	return a.change(ctx, contract.OriginHostSet, func() []datatype.AttributeID {
		ids := []datatype.AttributeID{avdef.AttrMovementState}
		if err == nil && a.setPosition(a.targetPan, a.targetTilt, a.targetZoom) {
			ids = append(ids, avdef.AttrMptzPosition)
		}
		a.movement = avdef.PhysicalMovementIdle
		return ids
	})
}

// startMovement records the target of a movement the port started and sets
// MovementState Moving
// (HandleMPTZSetPosition,
// CameraAvSettingsUserLevelManagementLogic.cpp:810-817).
func (a *AvSettings) startMovement(ctx context.Context, pan, tilt *int16, zoom *uint8) error {
	return a.commandChange(ctx, func() []datatype.AttributeID {
		a.targetPan, a.targetTilt, a.targetZoom = pan, tilt, zoom
		a.movement = avdef.PhysicalMovementMoving
		return []datatype.AttributeID{avdef.AttrMovementState}
	})
}

// avStatus answers a command with an IM status.
func avStatus(status contract.Status, format string, args ...any) error {
	return spec.Errorf(status, "CameraAvSettingsUserLevelManagement: "+format, args...)
}

// mptzSetPosition carries out MPTZSetPosition: a value needs its feature
// (INVALID_COMMAND) and must lie within its limits (CONSTRAINT_ERROR); at
// least one is required (INVALID_COMMAND); a camera that moves is BUSY;
// then the port starts the movement. Mirrors chip HandleMPTZSetPosition
// (CameraAvSettingsUserLevelManagementLogic.cpp:727-820); chip's
// CanChangeMPTZ (:799-801, BUSY) is the port's own refusal here.
func (a *AvSettings) mptzSetPosition(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[avdef.MptzSetPositionRequest](fields)
	if !ok {
		return nil, avStatus(contract.StatusInvalidCommand, "MPTZSetPosition payload %T", fields)
	}
	a.mu.Lock()
	panMin, panMax, tiltMin, tiltMax, zoomMax, moving := a.panMin, a.panMax, a.tiltMin, a.tiltMax, a.zoomMax, a.movement == avdef.PhysicalMovementMoving
	a.mu.Unlock()
	if req.Pan != nil {
		if !a.HasFeature(avdef.FeatureMechanicalPan) {
			return nil, avStatus(contract.StatusInvalidCommand, "Pan without MechanicalPan")
		}
		if *req.Pan > panMax || *req.Pan < panMin {
			return nil, avStatus(contract.StatusConstraintError, "Pan %d outside %d to %d", *req.Pan, panMin, panMax)
		}
	}
	if req.Tilt != nil {
		if !a.HasFeature(avdef.FeatureMechanicalTilt) {
			return nil, avStatus(contract.StatusInvalidCommand, "Tilt without MechanicalTilt")
		}
		if *req.Tilt > tiltMax || *req.Tilt < tiltMin {
			return nil, avStatus(contract.StatusConstraintError, "Tilt %d outside %d to %d", *req.Tilt, tiltMin, tiltMax)
		}
	}
	if req.Zoom != nil {
		if !a.HasFeature(avdef.FeatureMechanicalZoom) {
			return nil, avStatus(contract.StatusInvalidCommand, "Zoom without MechanicalZoom")
		}
		if *req.Zoom > zoomMax || *req.Zoom < ZoomMinValue {
			return nil, avStatus(contract.StatusConstraintError, "Zoom %d outside %d to %d", *req.Zoom, ZoomMinValue, zoomMax)
		}
	}
	if req.Pan == nil && req.Tilt == nil && req.Zoom == nil {
		return nil, avStatus(contract.StatusInvalidCommand, "MPTZSetPosition names no value")
	}
	if moving {
		return nil, avStatus(contract.StatusBusy, "the camera is moving")
	}
	if err := a.mech.MptzSetPosition(ctx, avdef.MPTZStruct(req)); err != nil {
		return nil, portError("MPTZSetPosition", err)
	}
	return nil, a.startMovement(ctx, req.Pan, req.Tilt, req.Zoom)
}

// mptzRelativeMove carries out MPTZRelativeMove: a delta needs its
// feature (INVALID_COMMAND) and may not exceed its axis' range
// (CONSTRAINT_ERROR); the target is the current position moved by the
// delta, held to the limits; at least one delta is required
// (INVALID_COMMAND); a camera that moves is BUSY. Mirrors chip
// HandleMPTZRelativeMove (CameraAvSettingsUserLevelManagementLogic.cpp:
// 822-971).
func (a *AvSettings) mptzRelativeMove(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[avdef.MptzRelativeMoveRequest](fields)
	if !ok {
		return nil, avStatus(contract.StatusInvalidCommand, "MPTZRelativeMove payload %T", fields)
	}
	a.mu.Lock()
	panMin, panMax, tiltMin, tiltMax, zoomMax, moving := int(a.panMin), int(a.panMax), int(a.tiltMin), int(a.tiltMax), int(a.zoomMax), a.movement == avdef.PhysicalMovementMoving
	pos := a.position
	a.mu.Unlock()
	var newPan, newTilt *int16
	var newZoom *uint8
	if req.PanDelta != nil {
		if !a.HasFeature(avdef.FeatureMechanicalPan) {
			return nil, avStatus(contract.StatusInvalidCommand, "PanDelta without MechanicalPan")
		}
		d, span := int(*req.PanDelta), panMax-panMin
		if d > span || d < -span {
			return nil, avStatus(contract.StatusConstraintError, "PanDelta %d outside ±%d", d, span)
		}
		newPan = ptr(int16(min(max(int(deref(pos.Pan))+d, panMin), panMax))) //nolint:gosec // held to the int16 limits
	}
	if req.TiltDelta != nil {
		if !a.HasFeature(avdef.FeatureMechanicalTilt) {
			return nil, avStatus(contract.StatusInvalidCommand, "TiltDelta without MechanicalTilt")
		}
		d, span := int(*req.TiltDelta), tiltMax-tiltMin
		if d > span || d < -span {
			return nil, avStatus(contract.StatusConstraintError, "TiltDelta %d outside ±%d", d, span)
		}
		newTilt = ptr(int16(min(max(int(deref(pos.Tilt))+d, tiltMin), tiltMax))) //nolint:gosec // held to the int16 limits
	}
	if req.ZoomDelta != nil {
		if !a.HasFeature(avdef.FeatureMechanicalZoom) {
			return nil, avStatus(contract.StatusInvalidCommand, "ZoomDelta without MechanicalZoom")
		}
		d, span := int(*req.ZoomDelta), zoomMax-1
		if d > span || d < -span {
			return nil, avStatus(contract.StatusConstraintError, "ZoomDelta %d outside ±%d", d, span)
		}
		newZoom = ptr(uint8(min(max(int(deref(pos.Zoom))+d, 1), zoomMax))) //nolint:gosec // held to 1 to ZoomMax, a uint8
	}
	if req.PanDelta == nil && req.TiltDelta == nil && req.ZoomDelta == nil {
		return nil, avStatus(contract.StatusInvalidCommand, "MPTZRelativeMove names no delta")
	}
	if moving {
		return nil, avStatus(contract.StatusBusy, "the camera is moving")
	}
	if err := a.mech.MptzRelativeMove(ctx, avdef.MPTZStruct{Pan: newPan, Tilt: newTilt, Zoom: newZoom}); err != nil {
		return nil, portError("MPTZRelativeMove", err)
	}
	return nil, a.startMovement(ctx, newPan, newTilt, newZoom)
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// checkPresetID holds a preset id to 1 to MaxPresets (CONSTRAINT_ERROR).
func (a *AvSettings) checkPresetID(id uint8) error {
	if id < 1 || id > a.maxPresets {
		return avStatus(contract.StatusConstraintError, "preset %d outside 1 to %d", id, a.maxPresets)
	}
	return nil
}

// mptzMoveToPreset carries out MPTZMoveToPreset: the id must lie in 1 to
// MaxPresets (CONSTRAINT_ERROR) and name a stored preset (NOT_FOUND); a
// camera that moves is BUSY; the port moves to the preset's settings.
// Mirrors chip HandleMPTZMoveToPreset
// (CameraAvSettingsUserLevelManagementLogic.cpp:973-1034).
func (a *AvSettings) mptzMoveToPreset(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[avdef.MptzMoveToPresetRequest](fields)
	if !ok {
		return nil, avStatus(contract.StatusInvalidCommand, "MPTZMoveToPreset payload %T", fields)
	}
	if err := a.checkPresetID(req.PresetId); err != nil {
		return nil, err
	}
	a.mu.Lock()
	i := slices.IndexFunc(a.mptzPresets, func(p avdef.MPTZPresetStruct) bool { return p.PresetId == req.PresetId })
	var settings avdef.MPTZStruct
	if i >= 0 {
		settings = a.mptzPresets[i].Settings
	}
	moving := a.movement == avdef.PhysicalMovementMoving
	a.mu.Unlock()
	if i < 0 {
		return nil, avStatus(contract.StatusNotFound, "no preset %d", req.PresetId)
	}
	if moving {
		return nil, avStatus(contract.StatusBusy, "the camera is moving")
	}
	if err := a.presets.MptzMoveToPreset(ctx, req.PresetId, settings); err != nil {
		return nil, portError("MPTZMoveToPreset", err)
	}
	return nil, a.startMovement(ctx, settings.Pan, settings.Tilt, settings.Zoom)
}

// mptzSavePreset carries out MPTZSavePreset: the current position is
// stored under the given id (1 to MaxPresets, CONSTRAINT_ERROR), or under
// the next free one; a new preset needs a free slot (RESOURCE_EXHAUSTED);
// the port may refuse it. Saving under the next free id moves it on.
// Mirrors chip HandleMPTZSavePreset
// (CameraAvSettingsUserLevelManagementLogic.cpp:1036-1151).
func (a *AvSettings) mptzSavePreset(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[avdef.MptzSavePresetRequest](fields)
	if !ok {
		return nil, avStatus(contract.StatusInvalidCommand, "MPTZSavePreset payload %T", fields)
	}
	a.mu.Lock()
	id := a.currentPresetID
	a.mu.Unlock()
	if req.PresetId != nil {
		if err := a.checkPresetID(*req.PresetId); err != nil {
			return nil, err
		}
		id = *req.PresetId
	}
	a.mu.Lock()
	i := slices.IndexFunc(a.mptzPresets, func(p avdef.MPTZPresetStruct) bool { return p.PresetId == id })
	updating := i >= 0 && req.PresetId != nil
	full := len(a.mptzPresets) >= int(a.maxPresets)
	a.mu.Unlock()
	if !updating && full {
		return nil, avStatus(contract.StatusResourceExhausted, "every one of %d presets is taken", a.maxPresets)
	}
	if err := a.presets.MptzSavePreset(ctx, id); err != nil {
		return nil, portError("MPTZSavePreset", err)
	}
	return nil, a.commandChange(ctx, func() []datatype.AttributeID {
		preset := avdef.MPTZPresetStruct{PresetId: id, Name: req.Name, Settings: a.position.Clone()}
		if j := slices.IndexFunc(a.mptzPresets, func(p avdef.MPTZPresetStruct) bool { return p.PresetId == id }); updating && j >= 0 {
			a.mptzPresets[j] = preset
		} else {
			a.mptzPresets = append(a.mptzPresets, preset)
		}
		if id == a.currentPresetID {
			a.updatePresetID()
		}
		return []datatype.AttributeID{avdef.AttrMptzPresets}
	})
}

// mptzRemovePreset carries out MPTZRemovePreset: the id must lie in 1 to
// MaxPresets (CONSTRAINT_ERROR) and name a stored preset (NOT_FOUND); the
// port may refuse; the preset is erased. Mirrors chip
// HandleMPTZRemovePreset (CameraAvSettingsUserLevelManagementLogic.cpp:
// 1153-1205).
func (a *AvSettings) mptzRemovePreset(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[avdef.MptzRemovePresetRequest](fields)
	if !ok {
		return nil, avStatus(contract.StatusInvalidCommand, "MPTZRemovePreset payload %T", fields)
	}
	if err := a.checkPresetID(req.PresetId); err != nil {
		return nil, err
	}
	a.mu.Lock()
	found := slices.ContainsFunc(a.mptzPresets, func(p avdef.MPTZPresetStruct) bool { return p.PresetId == req.PresetId })
	a.mu.Unlock()
	if !found {
		return nil, avStatus(contract.StatusNotFound, "no preset %d", req.PresetId)
	}
	if err := a.presets.MptzRemovePreset(ctx, req.PresetId); err != nil {
		return nil, portError("MPTZRemovePreset", err)
	}
	return nil, a.commandChange(ctx, func() []datatype.AttributeID {
		a.mptzPresets = slices.DeleteFunc(a.mptzPresets, func(p avdef.MPTZPresetStruct) bool { return p.PresetId == req.PresetId })
		return []datatype.AttributeID{avdef.AttrMptzPresets}
	})
}

// dptzSetViewport carries out DPTZSetViewport: the stream must be one of
// DPTZStreams (NOT_FOUND); the port applies the viewport, which the
// stream then reports. Mirrors chip HandleDPTZSetViewport
// (CameraAvSettingsUserLevelManagementLogic.cpp:1207-1232).
func (a *AvSettings) dptzSetViewport(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[avdef.DptzSetViewportRequest](fields)
	if !ok {
		return nil, avStatus(contract.StatusInvalidCommand, "DPTZSetViewport payload %T", fields)
	}
	if !a.knownVideoStreamID(req.VideoStreamId) {
		return nil, avStatus(contract.StatusNotFound, "no DPTZ stream %d", req.VideoStreamId)
	}
	if err := a.digital.DptzSetViewport(ctx, req.VideoStreamId, req.Viewport); err != nil {
		return nil, portError("DPTZSetViewport", err)
	}
	if err := a.updateStream(ctx, contract.OriginCommand, req.VideoStreamId, req.Viewport); err != nil {
		return nil, commitError(err)
	}
	return nil, nil
}

// dptzRelativeMove carries out DPTZRelativeMove: a ZoomDelta lies in
// -100 to 100 (CONSTRAINT_ERROR), checked first; the stream must be one of
// DPTZStreams (NOT_FOUND); the port moves the viewport and returns the one
// it arrived at, which the stream then reports. Mirrors chip
// HandleDPTZRelativeMove (CameraAvSettingsUserLevelManagementLogic.cpp:
// 1234-1271).
func (a *AvSettings) dptzRelativeMove(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[avdef.DptzRelativeMoveRequest](fields)
	if !ok {
		return nil, avStatus(contract.StatusInvalidCommand, "DPTZRelativeMove payload %T", fields)
	}
	if req.ZoomDelta != nil && (*req.ZoomDelta < -100 || *req.ZoomDelta > 100) {
		return nil, avStatus(contract.StatusConstraintError, "ZoomDelta %d outside -100 to 100", *req.ZoomDelta)
	}
	if !a.knownVideoStreamID(req.VideoStreamId) {
		return nil, avStatus(contract.StatusNotFound, "no DPTZ stream %d", req.VideoStreamId)
	}
	viewport, err := a.digital.DptzRelativeMove(ctx, req)
	if err != nil {
		return nil, portError("DPTZRelativeMove", err)
	}
	if err := a.updateStream(ctx, contract.OriginCommand, req.VideoStreamId, viewport); err != nil {
		return nil, commitError(err)
	}
	return nil, nil
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own change.
// The limits (PanMin … ZoomMax) are chip's SetPanMin … SetZoomMax
// (CameraAvSettingsUserLevelManagementLogic.cpp:340-413): each needs its
// feature ([specserver.ErrNotServed]) and a value within its constraint
// ([specserver.ErrInvalidValue]). MPTZPosition follows [AvSettings.SetPosition],
// MPTZPresets and DPTZStreams replace the lists; MaxPresets is fixed and
// MovementState follows the movement ([specserver.ErrNotHeld]). MPTZPresets
// holds at most MaxPresets presets ([specserver.ErrInvalidValue]). All or
// nothing: a value the store refuses leaves every attribute and the
// server's state as they were.
// ctx is the host's, entered as [AvSettings.SetPosition] enters it.
func (a *AvSettings) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	ids := slices.Sorted(maps.Keys(values))
	checked := make(map[datatype.AttributeID]any, len(ids))
	for _, id := range ids {
		if id == avdef.AttrMaxPresets || id == avdef.AttrMovementState {
			return fmt.Errorf("%w: camera: CameraAvSettingsUserLevelManagement attribute 0x%04X", specserver.ErrNotHeld, id)
		}
		v, err := a.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		if id == avdef.AttrMptzPresets {
			if n := len(listOf[avdef.MPTZPresetStruct](v)); n > int(a.maxPresets) { // "max maxPresets", which CheckSet does not resolve without peers
				return fmt.Errorf("%w: camera: %d MPTZPresets, MaxPresets %d", specserver.ErrInvalidValue, n, a.maxPresets)
			}
		}
		checked[id] = v
	}
	return a.change(ctx, contract.OriginHostSet, func() []datatype.AttributeID {
		a.setAttributesLocked(checked)
		return ids
	})
}

// setAttributesLocked applies checked values; the caller holds a.mu.
func (a *AvSettings) setAttributesLocked(checked map[datatype.AttributeID]any) {
	for id, v := range checked {
		switch id {
		case avdef.AttrPanMin:
			a.panMin, _ = v.(int16)
		case avdef.AttrPanMax:
			a.panMax, _ = v.(int16)
		case avdef.AttrTiltMin:
			a.tiltMin, _ = v.(int16)
		case avdef.AttrTiltMax:
			a.tiltMax, _ = v.(int16)
		case avdef.AttrZoomMax:
			a.zoomMax, _ = v.(uint8)
		case avdef.AttrMptzPosition:
			if p, ok := v.(avdef.MPTZStruct); ok {
				a.setPosition(p.Pan, p.Tilt, p.Zoom)
			}
		case avdef.AttrMptzPresets:
			a.mptzPresets = deepcopy.Each(listOf[avdef.MPTZPresetStruct](v))
			a.skipTakenPresetID()
		case avdef.AttrDptzStreams:
			a.dptzStreams = listOf[avdef.DPTZStruct](v)
		}
	}
}

// listOf is a stored list value as a slice.
func listOf[T spec.Encodable](v any) []T {
	switch l := v.(type) {
	case spec.List[T]:
		return slices.Clone([]T(l))
	case []T:
		return slices.Clone(l)
	}
	return nil
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (a *AvSettings) MatterDataVersion() datatype.DataVersion { return a.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets the change\'s context
// without its cancellation.
func (a *AvSettings) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return a.srv.OnAttributeChange(cb)
}

// MatterRead resolves an attribute.
func (a *AvSettings) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return a.srv.MatterRead(ctx, attrID)
}

// MatterWrite answers every write by the definition: no attribute is
// writable.
//
// It names the attributes the generated server's write changed.
func (a *AvSettings) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return a.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches an accepted command; a host's handler runs in
// its place ([specserver.SelfHeld.Handle]).
func (a *AvSettings) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &a.SelfHeld, cmdID, fields)
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] AvSettings wraps, whose lifecycle a type assertion on AvSettings
// would not otherwise find (decision A35).
func (a *AvSettings) MatterStart(ctx context.Context) error { return a.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] AvSettings wraps, so its quieter attributes' timers end
// with the server (decision A35).
func (a *AvSettings) MatterClose(ctx context.Context) error { return a.srv.MatterClose(ctx) }
