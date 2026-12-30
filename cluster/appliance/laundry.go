// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package appliance

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lwc "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// ErrLaundryValue reports a configured or device-set value outside the cluster's
// model.
var ErrLaundryValue = errors.New("appliance: laundry value outside the cluster's model")

// WasherListener is told about a controller's write that changed a
// LaundryWasherControls attribute, after it is stored — chip's
// OnSpinSpeedCurrentChanged / OnNumberOfRinsesChanged
// (laundry-washer-controls-delegate.h; LaundryWasherControlsCluster.cpp:92-94,
// :108-110). spin is nil for null. ctx is the write's, without its
// cancellation: the change is committed before the listener hears it.
type WasherListener interface {
	SpinSpeedCurrentChanged(ctx context.Context, spin *uint8)
	NumberOfRinsesChanged(ctx context.Context, rinses lwc.NumberOfRinsesEnum)
}

// WasherConfig carries the construction parameters.
type WasherConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features: [lwc.FeatureSpin], [lwc.FeatureRinse], or both.
	Features lwc.Feature
	// SpinSpeeds (SPIN) names the spin speeds: at most 16, each at most
	// 64 characters.
	SpinSpeeds []string
	// SpinSpeedCurrent (SPIN) is the initial index into SpinSpeeds; nil
	// is null.
	SpinSpeedCurrent *uint8
	// SupportedRinses (RINSE) lists the rinse counts the device offers,
	// at most 4.
	SupportedRinses []lwc.NumberOfRinsesEnum
	// NumberOfRinses (RINSE) is the initial rinse count, one of
	// SupportedRinses.
	NumberOfRinses lwc.NumberOfRinsesEnum
	// Listener, optional, is told about a controller's changes.
	Listener WasherListener
}

// WasherServer implements [contract.ClusterServer] for
// LaundryWasherControls.
type WasherServer struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv (laundry_typed.go).
	specserver.SelfHeld

	srv      *specserver.Server
	speeds   []string
	rinses   []lwc.NumberOfRinsesEnum
	listener WasherListener
}

// DryerListener is told about a controller's write that changed
// SelectedDrynessLevel, after it is stored, so the host can persist it as
// chip does (LaundryDryerControlsCluster.cpp:61-70); level is nil for
// null. ctx is the write's, without its cancellation: the change is
// committed before the listener hears it.
type DryerListener interface {
	SelectedDrynessLevelChanged(ctx context.Context, level *ldc.DrynessLevelEnum)
}

// DryerConfig carries the construction parameters.
type DryerConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// SupportedDrynessLevels lists the levels the device offers, 1 to 4.
	SupportedDrynessLevels []ldc.DrynessLevelEnum
	// SelectedDrynessLevel is the initial level, one of
	// SupportedDrynessLevels; nil is null.
	SelectedDrynessLevel *ldc.DrynessLevelEnum
	// Listener, optional, is told about a controller's changes.
	Listener DryerListener
}

// DryerServer implements [contract.ClusterServer] for LaundryDryerControls.
type DryerServer struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv (laundry_typed.go).
	specserver.SelfHeld

	srv      *specserver.Server
	levels   []ldc.DrynessLevelEnum
	listener DryerListener
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*WasherServer)(nil)
	_ contract.AttributeChangeNotifier = (*WasherServer)(nil)
	_ contract.ClusterDataVersion      = (*WasherServer)(nil)
	_ contract.ClusterServer           = (*DryerServer)(nil)
	_ contract.AttributeChangeNotifier = (*DryerServer)(nil)
	_ contract.ClusterDataVersion      = (*DryerServer)(nil)
)

// NewLaundryWasherControls builds a LaundryWasherControls server.
func NewLaundryWasherControls(cfg WasherConfig) (*WasherServer, error) {
	if err := versiondef.Check(cfg.Version, "appliance.WasherConfig"); err != nil {
		return nil, err
	}
	s := &WasherServer{speeds: slices.Clone(cfg.SpinSpeeds), rinses: slices.Clone(cfg.SupportedRinses), listener: cfg.Listener}
	srv, err := specserver.New(lwc.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Sink: washerRules{s}})
	if err != nil {
		return nil, fmt.Errorf("laundrywashercontrols: %w", err)
	}
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	values := map[datatype.AttributeID]any{}
	if s.HasFeature(lwc.FeatureSpin) {
		values[lwc.AttrSpinSpeeds] = slices.Clone(s.speeds)
		values[lwc.AttrSpinSpeedCurrent] = nullable(cfg.SpinSpeedCurrent)
	}
	if s.HasFeature(lwc.FeatureRinse) {
		values[lwc.AttrSupportedRinses] = uintList[lwc.NumberOfRinsesEnum](slices.Clone(s.rinses))
		values[lwc.AttrNumberOfRinses] = cfg.NumberOfRinses
	}
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values(values)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLaundryValue, err)
	}
	if s.HasFeature(lwc.FeatureSpin) {
		if err := s.checkSpin(cfg.SpinSpeedCurrent); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrLaundryValue, err)
		}
	}
	if s.HasFeature(lwc.FeatureRinse) {
		if err := s.checkRinses(cfg.NumberOfRinses); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrLaundryValue, err)
		}
	}
	return s, nil
}

// checkSpin is chip's SpinSpeedIndexValidity: null, or an index of a spin
// speed — CONSTRAINT_ERROR otherwise (LaundryWasherControlsCluster.cpp:115-130).
func (s *WasherServer) checkSpin(spin *uint8) error {
	if spin != nil && int(*spin) >= len(s.speeds) {
		return spec.Errorf(contract.StatusConstraintError, "laundrywashercontrols: SpinSpeedCurrent %d, %d spin speeds", *spin, len(s.speeds))
	}
	return nil
}

// checkRinses is chip's NumberOfRinsesValidity: one of SupportedRinses —
// INVALID_IN_STATE otherwise (LaundryWasherControlsCluster.cpp:132-145),
// an undefined rinse count included: the definition relaxes the enum of a
// written NumberOfRinses for it (the relaxation table of
// script/clustergen), so TC-WASHERCTRL-2.2 step 6 gets chip's answer.
func (s *WasherServer) checkRinses(r lwc.NumberOfRinsesEnum) error {
	if !slices.Contains(s.rinses, r) {
		return spec.Errorf(contract.StatusInvalidInState, "laundrywashercontrols: NumberOfRinses %d not supported", r)
	}
	return nil
}

// washerRules holds a controller's write to chip's rules after the
// definition's checks (specserver.Sink).
type washerRules struct{ s *WasherServer }

func (w washerRules) MatterWriteAttribute(_ context.Context, attrID datatype.AttributeID, value any) error {
	switch attrID {
	case lwc.AttrSpinSpeedCurrent:
		var spin *uint8
		if n, ok := value.(uint8); ok {
			spin = &n
		}
		return w.s.checkSpin(spin)
	case lwc.AttrNumberOfRinses:
		n, _ := value.(uint8)
		return w.s.checkRinses(lwc.NumberOfRinsesEnum(n))
	}
	return nil
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *WasherServer) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *WasherServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *WasherServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (s *WasherServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite applies a controller's SpinSpeedCurrent or NumberOfRinses
// write: the definition's checks, then chip's, then the listener hears of
// a change (LaundryWasherControlsCluster.cpp:49-67, :83-113).
//
// It names the attributes the generated server's write changed,
// which also decides whether the listener hears of it.
func (s *WasherServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := s.srv.MatterWrite(ctx, attrID, value)
	if err != nil || len(changed) == 0 || s.listener == nil {
		return changed, err
	}
	heard := context.WithoutCancel(ctx)
	switch attrID {
	case lwc.AttrSpinSpeedCurrent:
		s.listener.SpinSpeedCurrentChanged(heard, s.SpinSpeedCurrent())
	case lwc.AttrNumberOfRinses:
		s.listener.NumberOfRinsesChanged(heard, s.NumberOfRinses())
	}
	return changed, nil
}

// MatterInvoke answers every command: the cluster has none.
func (s *WasherServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// SpinSpeedCurrent returns the current spin speed index; nil for null or
// without SPIN.
func (s *WasherServer) SpinSpeedCurrent() *uint8 {
	v, _ := s.srv.Value(lwc.AttrSpinSpeedCurrent)
	if n, ok := v.(uint8); ok {
		return &n
	}
	return nil
}

// NumberOfRinses returns the current rinse count.
func (s *WasherServer) NumberOfRinses() lwc.NumberOfRinsesEnum {
	v, _ := s.srv.Value(lwc.AttrNumberOfRinses)
	n, _ := v.(uint8)
	return lwc.NumberOfRinsesEnum(n)
}

// SetSpinSpeedCurrent records a spin speed the device took (SPIN), checked
// as a controller's write is. ctx is the host's: entered
// (internal/hostcall.Enter), the change's observers see it, and the call
// is not abortable.
func (s *WasherServer) SetSpinSpeedCurrent(ctx context.Context, spin *uint8) error {
	if !s.HasFeature(lwc.FeatureSpin) {
		return spec.Errorf(contract.StatusUnsupportedAttribute, "laundrywashercontrols: SpinSpeedCurrent needs SPIN")
	}
	if err := s.checkSpin(spin); err != nil {
		return err
	}
	return s.srv.Set(ctx, lwc.AttrSpinSpeedCurrent, nullable(spin))
}

// SetNumberOfRinses records a rinse count the device took (RINSE), checked
// as a controller's write is. ctx is the host's, entered as
// [WasherServer.SetSpinSpeedCurrent] enters it.
func (s *WasherServer) SetNumberOfRinses(ctx context.Context, r lwc.NumberOfRinsesEnum) error {
	if !s.HasFeature(lwc.FeatureRinse) {
		return spec.Errorf(contract.StatusUnsupportedAttribute, "laundrywashercontrols: NumberOfRinses needs RINSE")
	}
	if err := s.checkRinses(r); err != nil {
		return err
	}
	return s.srv.Set(ctx, lwc.AttrNumberOfRinses, r)
}

// NewLaundryDryerControls builds a LaundryDryerControls server.
func NewLaundryDryerControls(cfg DryerConfig) (*DryerServer, error) {
	if err := versiondef.Check(cfg.Version, "appliance.DryerConfig"); err != nil {
		return nil, err
	}
	s := &DryerServer{levels: slices.Clone(cfg.SupportedDrynessLevels), listener: cfg.Listener}
	srv, err := specserver.New(ldc.Definition(cfg.Version), specserver.Selection{},
		specserver.Config{Sink: dryerRules{s}})
	if err != nil {
		return nil, fmt.Errorf("laundrydryercontrols: %w", err)
	}
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	var level any
	if cfg.SelectedDrynessLevel != nil {
		level = *cfg.SelectedDrynessLevel
	}
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values{
		ldc.AttrSupportedDrynessLevels: uintList[ldc.DrynessLevelEnum](slices.Clone(s.levels)),
		ldc.AttrSelectedDrynessLevel:   level,
	}); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLaundryValue, err)
	}
	if err := s.checkLevel(cfg.SelectedDrynessLevel); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLaundryValue, err)
	}
	return s, nil
}

// checkLevel is chip's SetSelectedDrynessLevel rule: null, or one of
// SupportedDrynessLevels — CONSTRAINT_ERROR otherwise
// (LaundryDryerControlsCluster.cpp:47-53).
func (s *DryerServer) checkLevel(level *ldc.DrynessLevelEnum) error {
	if level != nil && !slices.Contains(s.levels, *level) {
		return spec.Errorf(contract.StatusConstraintError, "laundrydryercontrols: SelectedDrynessLevel %d not supported", *level)
	}
	return nil
}

// dryerRules holds a controller's write to chip's rule (specserver.Sink).
type dryerRules struct{ s *DryerServer }

func (d dryerRules) MatterWriteAttribute(_ context.Context, _ datatype.AttributeID, value any) error {
	var level *ldc.DrynessLevelEnum
	if n, ok := value.(uint8); ok {
		l := ldc.DrynessLevelEnum(n)
		level = &l
	}
	return d.s.checkLevel(level)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *DryerServer) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *DryerServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *DryerServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (s *DryerServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite applies a controller's SelectedDrynessLevel write: the
// definition's checks, then chip's, then the listener hears of a change
// (LaundryDryerControlsCluster.cpp:115-128).
//
// It names the attributes the generated server's write changed,
// which also decides whether the listener hears of it.
func (s *DryerServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := s.srv.MatterWrite(ctx, attrID, value)
	if err == nil && len(changed) > 0 && s.listener != nil {
		s.listener.SelectedDrynessLevelChanged(context.WithoutCancel(ctx), s.SelectedDrynessLevel())
	}
	return changed, err
}

// MatterInvoke answers every command: the cluster has none.
func (s *DryerServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// SelectedDrynessLevel returns the selected level; nil for null.
func (s *DryerServer) SelectedDrynessLevel() *ldc.DrynessLevelEnum {
	v, _ := s.srv.Value(ldc.AttrSelectedDrynessLevel)
	if n, ok := v.(uint8); ok {
		l := ldc.DrynessLevelEnum(n)
		return &l
	}
	return nil
}

// SetSelectedDrynessLevel records a level the device took, checked as a
// controller's write is. ctx is the host's, entered as
// [WasherServer.SetSpinSpeedCurrent] enters it.
func (s *DryerServer) SetSelectedDrynessLevel(ctx context.Context, level *ldc.DrynessLevelEnum) error {
	if err := s.checkLevel(level); err != nil {
		return err
	}
	var v any
	if level != nil {
		v = *level
	}
	return s.srv.Set(ctx, ldc.AttrSelectedDrynessLevel, v)
}

// nullable turns an optional uint8 into a stored value, nil for null.
func nullable(p *uint8) any {
	if p == nil {
		return nil
	}
	return *p
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] DryerServer wraps, whose lifecycle a type assertion on DryerServer
// would not otherwise find.
func (s *DryerServer) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] DryerServer wraps, so its quieter attributes' timers end
// with the server.
func (s *DryerServer) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] WasherServer wraps, whose lifecycle a type assertion on WasherServer
// would not otherwise find.
func (s *WasherServer) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] WasherServer wraps, so its quieter attributes' timers end
// with the server.
func (s *WasherServer) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
