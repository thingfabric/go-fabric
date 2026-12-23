// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package appliance

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	mwo "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// The typed server's optional interfaces: Handle, Emit and SetBeforeWrite
// come from the embedded [specserver.SelfHeld]; SetAttributes holds the
// setters' rules.
var (
	_ specserver.AttributeSetter   = (*MicrowaveServer)(nil)
	_ specserver.CommandRegistrar  = (*MicrowaveServer)(nil)
	_ specserver.EventEmitting     = (*MicrowaveServer)(nil)
	_ specserver.BeforeWriteSetter = (*MicrowaveServer)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the device's own
// change, all or nothing, each value held to its setter's rule first —
// CookTime 1 to MaxCookTime ([MicrowaveServer.SetCookTime]), PowerSetting
// within the power limits (PWRNUM, [MicrowaveServer.SetPowerSetting]),
// SelectedWattIndex an index into SupportedWatts (WATTS,
// [MicrowaveServer.SetSelectedWattIndex]). The other attributes are the
// configuration's ([specserver.ErrNotHeld]). ctx is the host's, entered as
// [MicrowaveServer.SetCookTime] enters it.
func (s *MicrowaveServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	checked := make(map[datatype.AttributeID]any, len(values))
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case mwo.AttrCookTime:
			n, _ := v.(uint32)
			if n < 1 || n > s.MaxCookTime() {
				return spec.Errorf(contract.StatusConstraintError, "appliance: CookTime %d outside 1..%d", n, s.MaxCookTime())
			}
		case mwo.AttrPowerSetting:
			n, _ := v.(uint8)
			if err := s.checkPower(n); err != nil {
				return err
			}
		case mwo.AttrSelectedWattIndex:
			if n, _ := v.(uint8); n > s.maxWattIndex() {
				return spec.Errorf(contract.StatusConstraintError, "appliance: watt index %d above %d", n, s.maxWattIndex())
			}
		default:
			return fmt.Errorf("%w: appliance: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
		checked[id] = v
	}
	return s.srv.SetAttributes(ctx, specbase.Values(checked))
}
