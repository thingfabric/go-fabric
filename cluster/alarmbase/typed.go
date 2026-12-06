// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package alarmbase

import (
	"fmt"
	"maps"
	"slices"

	dwa "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specseam"
)

// The typed server's optional interfaces: Handle, Emit and SetBeforeWrite
// come from the embedded [specserver.SelfHeld]; SetAttributes holds chip's rules.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's own change,
// all or nothing, checked against each attribute's type first. Mask and
// State follow [Server.SetMask] and [Server.SetState] — chip's SetMask and
// SetState (AlarmBaseCluster.cpp:34-82): an alarm outside Supported, or a
// State outside the Mask, is refused ([ErrNotSupported]), a latched alarm
// stays active, and a changed State emits Notify. The TemperatureAlarm
// thresholds are [Server.SetThresholds]'. Supported and Latch are the
// configuration's: a different value is refused ([specserver.ErrNotHeld]). No
// Delegate is asked. The call holds the command queue from its first read
// of Mask and State to its last store, so a command cannot move them
// between the check and the change, and every value is checked before any
// is stored (R2-P6-conc-1586).
func (s *Server) SetAttributes(values map[datatype.AttributeID]any) error {
	ids := slices.Sorted(maps.Keys(values))
	s.op.Lock()
	defer s.op.Unlock()
	mask, state := s.Mask(), s.State()
	var setMask, setState bool
	thresholds := map[datatype.AttributeID]int16{}
	for _, id := range ids {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case dwa.AttrSupported, dwa.AttrLatch:
			fixed := s.supported
			if id == dwa.AttrLatch {
				fixed = s.latch
			}
			if n, _ := v.(uint32); n != fixed {
				return fmt.Errorf("%w: alarmbase: attribute 0x%04X is fixed at 0x%X", specserver.ErrNotHeld, id, fixed)
			}
		case dwa.AttrMask:
			mask, _ = v.(uint32)
			setMask = true
		case dwa.AttrState:
			state, _ = v.(uint32)
			setState = true
		default: // a TemperatureAlarm threshold, the only other served attribute
			t, _ := v.(int16)
			thresholds[id] = t
		}
	}
	if mask&^s.supported != 0 || (setState && state&^mask != 0) {
		return fmt.Errorf("%w: Mask 0x%X, State 0x%X, Supported 0x%X", ErrNotSupported, mask, state, s.supported)
	}
	// The thresholds first, all or nothing in the store; Mask and State,
	// checked above under the queue, cannot be refused after them.
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it (F-db91886c-10).
	tx := specseam.Begin(s.srv)
	defer tx.Close()
	if len(thresholds) > 0 {
		if err := s.setThresholds(tx, thresholds); err != nil {
			return err
		}
	}
	if setMask {
		if err := s.setMask(tx, contract.OriginHostSet, mask); err != nil {
			return err
		}
	}
	if setState {
		return s.setState(tx, contract.OriginHostSet, state, false)
	}
	return nil
}
