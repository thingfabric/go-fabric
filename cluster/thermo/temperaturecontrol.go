// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

package thermo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	tc "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// TemperatureControl (0x0056) is built on its generated definition
// (cluster/spec/temperaturecontrol; ADR 0013): the ids, the
// feature-dependent attribute list, FeatureMap, ClusterRevision, the
// feature selection check (TN or TL, exactly one; STEP only with TN), the
// privileges and the write answers come from it. matter.js's
// TemperatureControlServer (packages/node/src/behaviors/temperature-control/
// TemperatureControlServer.ts) adds nothing to the generated behavior, and
// SetTemperature is the host's. The rules this server adds are those of
// Matter Application Cluster Specification 1.6.1 §8.8 TemperatureControl
// as connectedhomeip's server implements them — the authority for a
// cluster matter.js has no server logic for
// (src/app/clusters/temperature-control-server/TemperatureControlCluster.cpp
// at the harness pin 043d5633caf595cf69465d9fe9ae69d58b729ab9):
//
//   - only the field of the server's own feature is read; the other one is
//     ignored (HandleSetTemperature, TemperatureControlCluster.cpp:167-220,
//     reads TargetTemperature under TN, TargetTemperatureLevel under TL);
//   - the own field missing is INVALID_COMMAND;
//   - a TargetTemperature outside MinTemperature..MaxTemperature, or with
//     STEP not on a step from MinTemperature, is CONSTRAINT_ERROR
//     (SetTemperatureSetpoint, :116-129);
//   - a TargetTemperatureLevel not below the length of
//     SupportedTemperatureLevels is CONSTRAINT_ERROR
//     (SetSelectedTemperatureLevel, :131-140);
//   - a change the device cannot accept now is INVALID_IN_STATE (:191,
//     :215) — the host says so with [ErrTemperatureRefused]; any other
//     host error is FAILURE;
//   - on success TemperatureSetpoint / SelectedTemperatureLevel become the
//     requested value;
//   - MaxTemperature need not lie on a Step from MinTemperature: the
//     constructor checks Step only against 1..Max-Min (:48-51).

// TemperatureControlConfig carries the construction parameters.
type TemperatureControlConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features: TemperatureControlFeatureNumber or
	// TemperatureControlFeatureLevel, exactly one; Step only with Number.
	Features tc.Feature
	// Setter carries out SetTemperature; required.
	Setter tc.TemperatureSetter

	// MinTemperature and MaxTemperature (TN, fixed) bound the setpoint;
	// MinTemperature is at most MaxTemperature - 1.
	MinTemperature, MaxTemperature int16
	// Step (STEP, fixed) is 1 to MaxTemperature - MinTemperature.
	Step int16
	// TemperatureSetpoint (TN) is the initial setpoint, within Min..Max.
	TemperatureSetpoint int16

	// SupportedTemperatureLevels (TL) names the levels: at most 32, each
	// at most 16 characters.
	SupportedTemperatureLevels []string
	// SelectedTemperatureLevel (TL) is the initial level, an index into
	// SupportedTemperatureLevels and at most 31.
	SelectedTemperatureLevel uint8
}

// TemperatureControl configuration errors.
var (
	ErrNoTemperatureSetter     = errors.New("thermo: a TemperatureSetter is required")
	ErrTemperatureControlValue = errors.New("thermo: value outside the cluster's model")
)

// ErrTemperatureRefused is what a [tc.TemperatureSetter] returns (or wraps)
// when the device cannot accept a temperature change at the time, such as
// one built not to change its setting while it runs (Application Cluster
// §8.2.6.1.3). The server answers INVALID_IN_STATE, as connectedhomeip's
// HandleSetTemperature does (TemperatureControlCluster.cpp:191, :215 at
// 043d5633).
var ErrTemperatureRefused = errors.New("thermo: the device cannot accept the change now")

// TemperatureControlServer implements [contract.ClusterServer] for
// TemperatureControl. The lists, globals and privileges are the embedded
// [specserver.Elements]'s.
type TemperatureControlServer struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	*specserver.Elements
	cluster.AttributeChanges
	// held routes MatterInvoke through [specserver.InvokeHeld] — the response
	// checked with the server's attributes (the request's model check is
	// the endpoint dispatcher's, [specserver.CheckRequest]), a
	// host handler ([TemperatureControlServer.Handle]) ahead of the
	// server's own logic; events and veto are the server's.
	held   specserver.SelfHeld
	events specserver.Events
	veto   specserver.WriteVeto

	embedded contract.DataVersionTracker
	cfg      TemperatureControlConfig

	// op serialises SetTemperature from the Setter's call to the store,
	// so the attribute ends at the value the Setter heard last; a one-slot
	// channel, so a waiter can leave with its request context. The change
	// is reported after op is released.
	op chan struct{}
	// asking counts the calls of the Setter that run.
	asking atomic.Int32

	// mu guards level and setpoint.
	mu       sync.Mutex
	setpoint int16
	level    uint8
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*TemperatureControlServer)(nil)
	_ contract.ClusterDataVersion      = (*TemperatureControlServer)(nil)
	_ contract.AttributeChangeNotifier = (*TemperatureControlServer)(nil)
)

// NewTemperatureControl builds a TemperatureControl server.
func NewTemperatureControl(cfg TemperatureControlConfig) (*TemperatureControlServer, error) {
	if err := versiondef.Check(cfg.Version, "thermo.TemperatureControlConfig"); err != nil {
		return nil, err
	}
	if cfg.Setter == nil {
		return nil, ErrNoTemperatureSetter
	}
	s := &TemperatureControlServer{profile: cfg.Version, cfg: cfg, op: make(chan struct{}, 1)}
	srv, err := newHeld(tc.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)}, specserver.LocalRead(s), s.invoke)
	if err != nil {
		return nil, fmt.Errorf("thermo: %w", err)
	}
	s.Elements, s.held = srv.Elements, specserver.NewSelfHeld(srv)
	s.cfg.SupportedTemperatureLevels = slices.Clone(cfg.SupportedTemperatureLevels)
	if err := s.checkConfig(); err != nil {
		return nil, err
	}
	s.setpoint, s.level = cfg.TemperatureSetpoint, cfg.SelectedTemperatureLevel
	return s, nil
}

// checkConfig holds the fixed attributes and the initial state to the
// definition's constraints.
func (s *TemperatureControlServer) checkConfig() error {
	c := s.cfg
	if s.Serves(tc.AttrMinTemperature) {
		// MinTemperature "max maxTemperature - 1".
		if int32(c.MinTemperature) > int32(c.MaxTemperature)-1 {
			return fmt.Errorf("%w: MinTemperature %d, MaxTemperature %d", ErrTemperatureControlValue, c.MinTemperature, c.MaxTemperature)
		}
		if s.Serves(tc.AttrStep) {
			// Step "1 to maxTemperature - minTemperature"; MaxTemperature
			// need not be on a step, as chip's constructor does not ask it
			// to be (TemperatureControlCluster.cpp:48-51).
			if c.Step < 1 || int32(c.Step) > int32(c.MaxTemperature)-int32(c.MinTemperature) {
				return fmt.Errorf("%w: Step %d", ErrTemperatureControlValue, c.Step)
			}
		}
		if err := s.checkTarget(c.TemperatureSetpoint); err != nil {
			return fmt.Errorf("%w: TemperatureSetpoint %d", ErrTemperatureControlValue, c.TemperatureSetpoint)
		}
	}
	if s.Serves(tc.AttrSupportedTemperatureLevels) {
		list := s.Definition().Attribute(tc.AttrSupportedTemperatureLevels).Constraint
		if int64(len(c.SupportedTemperatureLevels)) > list.Max.Int {
			return fmt.Errorf("%w: %d temperature levels, at most %d", ErrTemperatureControlValue, len(c.SupportedTemperatureLevels), list.Max.Int)
		}
		for _, l := range c.SupportedTemperatureLevels {
			if int64(spec.StringLength(l)) > list.Entry.Max.Int {
				return fmt.Errorf("%w: temperature level %q longer than %d", ErrTemperatureControlValue, l, list.Entry.Max.Int)
			}
		}
		if err := s.checkLevel(c.SelectedTemperatureLevel); err != nil {
			return fmt.Errorf("%w: SelectedTemperatureLevel %d", ErrTemperatureControlValue, c.SelectedTemperatureLevel)
		}
	}
	return nil
}

// checkTarget is the TN rule: within Min..Max, and with STEP on a step
// from MinTemperature.
func (s *TemperatureControlServer) checkTarget(t int16) error {
	c := s.cfg
	if t < c.MinTemperature || t > c.MaxTemperature {
		return constraintError(fmt.Sprintf("thermo: TargetTemperature %d outside %d..%d", t, c.MinTemperature, c.MaxTemperature))
	}
	if s.Serves(tc.AttrStep) && (int32(t)-int32(c.MinTemperature))%int32(c.Step) != 0 {
		return constraintError(fmt.Sprintf("thermo: TargetTemperature %d not on a step of %d from %d", t, c.Step, c.MinTemperature))
	}
	return nil
}

// checkLevel is the TL rule: below the length of SupportedTemperatureLevels
// (and so within SelectedTemperatureLevel's "max 31").
func (s *TemperatureControlServer) checkLevel(l uint8) error {
	limit := s.Definition().Attribute(tc.AttrSelectedTemperatureLevel).Constraint.Max.Int
	if int(l) >= len(s.cfg.SupportedTemperatureLevels) || int64(l) > limit {
		return constraintError(fmt.Sprintf("thermo: TargetTemperatureLevel %d, %d levels supported", l, len(s.cfg.SupportedTemperatureLevels)))
	}
	return nil
}

func (s *TemperatureControlServer) tracker() *contract.DataVersionTracker {
	return &s.embedded
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *TemperatureControlServer) MatterDataVersion() datatype.DataVersion {
	return s.tracker().Current()
}

// MatterRead resolves an attribute.
func (s *TemperatureControlServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.Serves(attrID) {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.valueLocked(attrID), true
}

// valueLocked is the value of attrID, which the server serves; the caller holds
// s.mu.
func (s *TemperatureControlServer) valueLocked(attrID datatype.AttributeID) any {
	switch attrID {
	case tc.AttrTemperatureSetpoint:
		return s.setpoint
	case tc.AttrMinTemperature:
		return s.cfg.MinTemperature
	case tc.AttrMaxTemperature:
		return s.cfg.MaxTemperature
	case tc.AttrStep:
		return s.cfg.Step
	case tc.AttrSelectedTemperatureLevel:
		return s.level
	}
	// SupportedTemperatureLevels, the last attribute Serves admits.
	return slices.Clone(s.cfg.SupportedTemperatureLevels)
}

// MatterWrite refuses every write: every attribute is read-only, and the
// definition answers each with its status.
func (s *TemperatureControlServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	v, err := s.ValidateWrite(attrID, value, nil)
	if err != nil {
		return nil, err
	}
	if err := s.veto.Check(ctx, attrID, spec.Stored(tc.Definition(s.profile).Attribute(attrID).Type, v)); err != nil {
		return nil, err
	}
	return nil, nil
}

// MatterInvoke carries out SetTemperature: the request is checked against
// the rules above, the host applies it, and the setpoint or level becomes
// the requested one. The command answers with a status only.
func (s *TemperatureControlServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if !s.Accepts(cmdID) {
		return nil, im.UnsupportedCommandf("thermo: command 0x%02X is not supported", cmdID)
	}
	return specserver.InvokeHeld(ctx, &s.held, cmdID, fields)
}

// invoke is the server's own SetTemperature, which [specserver.InvokeHeld] runs
// when the host registered no handler.
func (s *TemperatureControlServer) invoke(ctx context.Context, _ datatype.CommandID, fields any) (any, error) {
	req, ok := specserver.RequestOf[tc.SetTemperatureRequest](fields)
	if !ok {
		return nil, invalidCommand(fmt.Sprintf("thermo: SetTemperature fields %T", fields))
	}
	number := s.HasFeature(tc.FeatureTemperatureNumber)
	// Only the own feature's field is read; the other is ignored, as chip's
	// HandleSetTemperature does (TemperatureControlCluster.cpp:174-217).
	if number {
		req.TargetTemperatureLevel = nil
	} else {
		req.TargetTemperature = nil
	}
	switch {
	// A missing field of the own feature: INVALID_COMMAND, as chip
	// answers it (TemperatureControlCluster.cpp:176, :196).
	case number && req.TargetTemperature == nil:
		return nil, invalidCommand("thermo: TargetTemperature missing")
	case !number && req.TargetTemperatureLevel == nil:
		return nil, invalidCommand("thermo: TargetTemperatureLevel missing")
	}
	var err error
	if number {
		err = s.checkTarget(*req.TargetTemperature)
	} else {
		err = s.checkLevel(*req.TargetTemperatureLevel)
	}
	if err != nil {
		return nil, err
	}
	// Told after op is released: a change listener that invokes
	// SetTemperature on this goroutine does not wait for this command.
	defer s.tellQueued()
	// One command at a time from the Setter's call to the store: two
	// controllers' SetTemperature store in the order the Setter heard them.
	select {
	case s.op <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("thermo: SetTemperature: %w", ctx.Err())
	}
	defer func() { <-s.op }()
	if err := s.ask(ctx, req); err != nil {
		if errors.Is(err, ErrTemperatureRefused) {
			// INVALID_IN_STATE, as chip answers a change the device
			// cannot accept (TemperatureControlCluster.cpp:191, :215 at 043d5633).
			return nil, spec.Errorf(contract.StatusInvalidInState, "thermo: SetTemperature: %w", err)
		}
		return nil, fmt.Errorf("thermo: SetTemperature: %w", err)
	}
	// The requested value becomes the attribute's, as chip's
	// SetTemperatureSetpoint / SetSelectedTemperatureLevel set it
	// (TemperatureControlCluster.cpp:127, :138).
	if number {
		s.store(ctx, contract.OriginCommand, tc.AttrTemperatureSetpoint, func() { s.setpoint = *req.TargetTemperature })
	} else {
		s.store(ctx, contract.OriginCommand, tc.AttrSelectedTemperatureLevel, func() { s.level = *req.TargetTemperatureLevel })
	}
	return nil, nil
}

// SetTemperatureSetpoint records a setpoint the device took on its own
// (TN); it is refused outside the cluster's rules.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. It is not abortable.
func (s *TemperatureControlServer) SetTemperatureSetpoint(ctx context.Context, t int16) error {
	ctx = hostcall.Enter(ctx)
	if !s.Serves(tc.AttrTemperatureSetpoint) {
		return fmt.Errorf("%w: TemperatureSetpoint needs the TN feature", ErrTemperatureControlValue)
	}
	if err := s.checkTarget(t); err != nil {
		return fmt.Errorf("%w: %w", ErrTemperatureControlValue, err)
	}
	s.store(ctx, contract.OriginHostSet, tc.AttrTemperatureSetpoint, func() { s.setpoint = t })
	s.tellInbound()
	return nil
}

// SetSelectedTemperatureLevel records a level the device took on its own
// (TL); it is refused outside SupportedTemperatureLevels. ctx is the
// host's, entered as [TemperatureControlServer.SetTemperatureSetpoint]
// enters it.
func (s *TemperatureControlServer) SetSelectedTemperatureLevel(ctx context.Context, l uint8) error {
	ctx = hostcall.Enter(ctx)
	if !s.Serves(tc.AttrSelectedTemperatureLevel) {
		return fmt.Errorf("%w: SelectedTemperatureLevel needs the TL feature", ErrTemperatureControlValue)
	}
	if err := s.checkLevel(l); err != nil {
		return fmt.Errorf("%w: %w", ErrTemperatureControlValue, err)
	}
	s.store(ctx, contract.OriginHostSet, tc.AttrSelectedTemperatureLevel, func() { s.level = l })
	s.tellInbound()
	return nil
}

// store runs set under the lock and queues the change of attr there, when it is
// one, after the data version advanced. It tells nothing: the caller does, once
// it does not hold op.
func (s *TemperatureControlServer) store(ctx context.Context, origin contract.Origin, attr datatype.AttributeID, set func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := changetx.Snapshot([]datatype.AttributeID{attr}, s.valueLocked)
	set()
	if changed := changetx.Changed(before, s.valueLocked); len(changed) > 0 {
		s.tracker().Bump()
		s.Locked(&s.mu).NotifyValues(ctx, origin, changed)
	}
}

// tellQueued tells what is queued, unless another goroutine is telling.
func (s *TemperatureControlServer) tellQueued() { s.Lock(&s.mu).Unlock() }

// ask hands the Setter a temperature. The host may report from inside the call
// ([TemperatureControlServer.tellInbound]).
func (s *TemperatureControlServer) ask(ctx context.Context, req tc.SetTemperatureRequest) error {
	s.asking.Add(1)
	defer s.asking.Add(-1)
	return s.cfg.Setter.SetTemperature(ctx, req.TargetTemperature, req.TargetTemperatureLevel)
}

// tellInbound tells what an inbound setter queued, unless the Setter is being
// asked: the inbound one may run inside that call, under op, which a listener's
// command would wait for. The command tells it once op is free.
func (s *TemperatureControlServer) tellInbound() {
	if s.asking.Load() == 0 {
		s.tellQueued()
	}
}

func constraintError(msg string) error { return spec.Errorf(contract.StatusConstraintError, "%s", msg) }

func invalidCommand(msg string) error { return spec.Errorf(contract.StatusInvalidCommand, "%s", msg) }
