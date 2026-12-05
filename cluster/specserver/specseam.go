// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver

import (
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/specseam"
)

func init() {
	specseam.SetAttributesStored = func(server any, origin contract.Origin, values map[datatype.AttributeID]any, stored func()) error {
		s, ok := server.(*Server)
		if !ok {
			return fmt.Errorf("specserver: SetAttributesStored on %T, not a *specserver.Server", server)
		}
		return s.setAttributesStored(nil, origin, values, stored)
	}
	specseam.Begin = func(server any) *changetx.Tx {
		if s, ok := server.(*Server); ok {
			return changetx.Begin(&s.changes)
		}
		return changetx.Begin(nobody{})
	}
	specseam.SetAttributesIn = func(server any, tx *changetx.Tx, origin contract.Origin, values map[datatype.AttributeID]any) error {
		s, ok := server.(*Server)
		if !ok {
			return fmt.Errorf("specserver: SetAttributesIn on %T, not a *specserver.Server", server)
		}
		return s.setAttributesStored(tx, origin, values, nil)
	}
	specseam.MarkChangedIn = func(server any, tx *changetx.Tx, attrIDs ...datatype.AttributeID) error {
		s, ok := server.(*Server)
		if !ok {
			return fmt.Errorf("specserver: MarkChangedIn on %T, not a *specserver.Server", server)
		}
		return s.markChanged(tx, attrIDs...)
	}
	specseam.MarkQuietChangedIn = func(server any, tx *changetx.Tx, attrID datatype.AttributeID) error {
		s, ok := server.(*Server)
		if !ok {
			return fmt.Errorf("specserver: MarkQuietChangedIn on %T, not a *specserver.Server", server)
		}
		return s.markQuietChanged(tx, attrID)
	}
}

// nobody is the listener set of a collector [specseam.Begin] makes for a
// server that is no *Server: it tells nobody.
type nobody struct{}

func (nobody) NotifyFrom(contract.Origin, ...datatype.AttributeID)  {}
func (nobody) ChangedFrom(contract.Origin, ...datatype.AttributeID) {}
func (nobody) ReportFrom(contract.Origin, ...datatype.AttributeID)  {}
