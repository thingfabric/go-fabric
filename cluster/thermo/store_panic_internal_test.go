// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo

import (
	"bytes"
	"context"
	"errors"
	"testing"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
)

// brokenPorts is a PresetStore and a SchedulePort that fail on demand.
type brokenPorts struct {
	presets, handle []byte
	saves           int
	// onSave and onSchedules run first; what they answer or raise is the call's.
	onSave      func(save int) error
	onSchedules func() error
}

func (*brokenPorts) LoadPresets(context.Context) (presets, activeHandle []byte, ok bool, err error) {
	return nil, nil, false, nil
}

func (p *brokenPorts) SavePresets(_ context.Context, presets, activeHandle []byte) error {
	p.saves++
	if p.onSave != nil {
		if err := p.onSave(p.saves); err != nil {
			return err
		}
	}
	p.presets, p.handle = bytes.Clone(presets), bytes.Clone(activeHandle)
	return nil
}

func (*brokenPorts) SetActiveSchedule(context.Context, []byte) error { return nil }

func (p *brokenPorts) CommitSchedules(context.Context, []tdef.ScheduleStruct) error {
	if p.onSchedules != nil {
		return p.onSchedules()
	}
	return nil
}

// TestACommitWhoseSchedulesFailKeepsNoPresets: presets and schedules are committed in
// one; a port that refuses the schedules, or panics over them, leaves the presets as they
// were, served and stored, also when the store panics over taking them back, and every
// later write goes through.
func TestACommitWhoseSchedulesFailKeepsNoPresets(t *testing.T) {
	t.Parallel()
	refuse := func() error { return errors.New("the port refuses") }
	for name, tc := range map[string]struct {
		onSchedules func() error
		panicAt     int // the save that panics, 0 for none
		panicked    bool
	}{
		"refused":                          {refuse, 0, false},
		"a panic of the port":              {func() error { panic("the port is broken") }, 0, true},
		"refused, the undo panics as well": {refuse, 2, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &brokenPorts{}
			s := presetsAndSchedulesServer(t, func(c *ThermostatConfig) { c.PresetStore, c.SchedulePort = p, p })
			if err := s.SetPresets(t.Context(), s.Presets()); err != nil {
				t.Fatal(err)
			}
			stored := p.presets
			p.saves, p.onSchedules = 0, tc.onSchedules
			p.onSave = func(save int) error {
				if save == tc.panicAt {
					panic("the store is broken")
				}
				return nil
			}
			both := []datatype.AttributeID{tdef.AttrPresets, tdef.AttrSchedules}
			atomicAs(t, s, tdef.AtomicRequestTypeBeginWrite, both)
			before := len(s.Presets())
			stage(t, s, tdef.AttrPresets, append(s.Presets(), newUnoccupiedPreset()))
			stage(t, s, tdef.AttrSchedules, []tdef.ScheduleStruct{scheduleAt(360)})
			err := observe.Caught(func() error {
				_, err := s.MatterInvoke(peerContext(), tdef.CmdAtomicRequest, tdef.AtomicRequestRequest{RequestType: tdef.AtomicRequestTypeCommitWrite, AttributeRequests: both})
				return err
			})
			if got := observe.Panicked(err); got != tc.panicked {
				t.Errorf("the commit ended with %v, want a panic: %t", err, tc.panicked)
			}
			if got := len(s.Presets()); got != before {
				t.Errorf("%d presets after the failed commit, want %d", got, before)
			}
			if got := len(s.Schedules()); got != 0 {
				t.Errorf("%d schedules after the failed commit, want none", got)
			}
			p.onSchedules, p.onSave = nil, nil
			if err := s.SetOccupiedHeatingSetpoint(t.Context(), 2100); err != nil {
				t.Errorf("a later write: %v", err)
			}
			if err := s.SetActivePresetHandle(t.Context(), []byte{0x01}); err != nil {
				t.Errorf("a later preset: %v", err)
			}
			if !bytes.Equal(p.presets, stored) {
				t.Errorf("the store holds %x after the next save, want the presets before the commit, %x", p.presets, stored)
			}
		})
	}
}

// TestASetpointWriteOutlivesAPresetStoreThatPanics: the setpoint a controller writes
// stands, the active preset goes, and no later write waits for the one whose save
// panicked. The next one brings the store up to date.
func TestASetpointWriteOutlivesAPresetStoreThatPanics(t *testing.T) {
	t.Parallel()
	p := &brokenPorts{}
	s := presetsAndSchedulesServer(t, func(c *ThermostatConfig) { c.PresetStore = p })
	if err := s.SetActivePresetHandle(t.Context(), []byte{0x01}); err != nil {
		t.Fatal(err)
	}
	p.saves = 0
	p.onSave = func(save int) error {
		if save == 1 {
			panic("the store is broken")
		}
		return nil
	}
	for i, v := range []int16{1900, 1800} {
		if _, err := s.MatterWrite(peerContext(), tdef.AttrOccupiedHeatingSetpoint, v); err != nil && !observe.Panicked(err) {
			t.Fatalf("write %d: %v", i, err)
		}
		if got, _ := s.MatterRead(peerContext(), tdef.AttrOccupiedHeatingSetpoint); got != v {
			t.Errorf("write %d: the setpoint is %v, want %d", i, got, v)
		}
	}
	if p.handle != nil {
		t.Errorf("the store holds the active preset %x after the second write, want none", p.handle)
	}
}
