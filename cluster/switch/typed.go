// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package switchserver

import (
	"context"
	"fmt"
	"maps"
	"slices"

	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// The typed server's optional interfaces: Handle, Emit and SetBeforeWrite
// are the embedded store's; SetAttributes runs the press logic.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: CurrentPosition is the
// host's write of the position it debounced itself
// ([Server.SetCurrentPosition] — matter.js's write of
// state.currentPosition, which the press logic and its events follow,
// SwitchServer.ts:177-190); NumberOfPositions and MultiPressMax are the
// configuration's ([specserver.ErrNotHeld]). ctx is the host's, entered as
// [Server.SetRawPosition] enters it.
func (s *Server) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	var position uint8
	set := false
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		if id != swdef.AttrCurrentPosition {
			return fmt.Errorf("%w: switch: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
		position, _ = v.(uint8)
		set = true
	}
	if !set {
		return nil
	}
	return s.SetCurrentPosition(ctx, position)
}
