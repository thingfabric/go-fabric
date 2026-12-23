// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modebase

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"

	"thingfabric.dev/go-fabric/cluster/specserver"
)

// The typed server's optional interfaces: Handle, Emit and SetBeforeWrite
// come from the embedded [specserver.SelfHeld]; SetAttributes is
// [Server.SetCurrentMode]'s.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's own change,
// all or nothing. CurrentMode follows [Server.SetCurrentMode] (a supported
// mode, [ErrUnsupportedMode] otherwise); SupportedModes is the
// configuration's ([specserver.ErrNotHeld]). ctx is the host's, entered as
// [Server.SetCurrentMode] enters it.
func (s *Server) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	var mode uint8
	set := false
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.inst.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		if id != rvcrunmode.AttrCurrentMode {
			return fmt.Errorf("%w: modebase: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
		mode, _ = v.(uint8)
		set = true
	}
	if !set {
		return nil
	}
	return s.SetCurrentMode(ctx, mode)
}
