// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package filter

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	carbon "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// The typed server's optional interfaces: Handle, Emit and SetBeforeWrite
// come from the embedded [specserver.SelfHeld]; SetAttributes holds the
// configuration's attributes fixed.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's own change of
// Condition, ChangeIndication, InPlaceIndicator and LastChangedTime — the
// attributes [Server.SetState] sets — all or nothing, checked against the
// definition (a ChangeIndication its feature selection does not admit is
// [specserver.ErrInvalidValue]), stored and reported; no LastChangedTimeWriter is
// called. DegradationDirection and ReplacementProductList are the
// configuration's: a different value is refused ([specserver.ErrNotHeld]).
// ctx is the host's, entered as [Server.SetState] enters it.
func (s *Server) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case hepa.AttrDegradationDirection:
			if fixed, _ := s.srv.Value(id); !reflect.DeepEqual(v, fixed) {
				return fmt.Errorf("%w: filter: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
			}
		case hepa.AttrReplacementProductList:
			if got, ok := productsOf(v); !ok || !slices.Equal(got, s.cfg.ReplacementProducts) {
				return fmt.Errorf("%w: filter: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
			}
		}
	}
	return s.srv.SetAttributes(ctx, specbase.Values(values))
}

// productsOf is a ReplacementProductList as a host gives it — either
// cluster's generated entries — or as the server stores it, converted
// entry by entry to [hepa.ReplacementProductStruct].
func productsOf(v any) ([]hepa.ReplacementProductStruct, bool) {
	switch l := v.(type) {
	case spec.List[hepa.ReplacementProductStruct]:
		return []hepa.ReplacementProductStruct(l), true
	case []hepa.ReplacementProductStruct:
		return l, true
	case spec.List[carbon.ReplacementProductStruct]:
		return productsOf([]carbon.ReplacementProductStruct(l))
	case []carbon.ReplacementProductStruct:
		out := make([]hepa.ReplacementProductStruct, len(l))
		for i, e := range l {
			out[i] = hepa.ReplacementProductStruct{ProductIdentifierType: hepa.ProductIdentifierTypeEnum(e.ProductIdentifierType), ProductIdentifierValue: e.ProductIdentifierValue}
		}
		return out, true
	default:
		return nil, false
	}
}
