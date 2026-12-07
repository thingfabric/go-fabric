// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package media

import (
	"fmt"

	woldef "thingfabric.dev/go-fabric/cluster/spec/wakeonlan"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

func wakeOnLanValues(st woldef.State) map[datatype.AttributeID]any {
	return map[datatype.AttributeID]any{
		woldef.AttrMacAddress:       st.MacAddress,
		woldef.AttrLinkLocalAddress: st.LinkLocalAddress,
	}
}

// WakeOnLanConfig carries the construction parameters of a WakeOnLan
// server; the cluster has no commands.
type WakeOnLanConfig struct {
	// Attributes lists the optional attributes served: AttrMacAddress,
	// AttrLinkLocalAddress.
	Attributes []datatype.AttributeID
	// Initial is the state the server starts with.
	Initial woldef.State
}

// WakeOnLanServer is a WakeOnLan (0x0503) server.
type WakeOnLanServer struct {
	*specserver.Server
	stateful[woldef.State]
}

// NewWakeOnLan builds a WakeOnLan server.
func NewWakeOnLan(cfg WakeOnLanConfig) (*WakeOnLanServer, error) {
	srv, err := specserver.New(woldef.Definition, specserver.Selection{Attributes: cfg.Attributes},
		specserver.Config{})
	if err != nil {
		return nil, fmt.Errorf("media: WakeOnLan: %w", err)
	}
	s := &WakeOnLanServer{Server: srv}
	if err := s.init(srv, cfg.Initial, wakeOnLanValues, woldef.State.Clone, storeState[woldef.State]); err != nil {
		return nil, fmt.Errorf("media: WakeOnLan: %w", err)
	}
	return s, nil
}

// SetAttributes implements [specserver.AttributeSetter] ([stateful.setAttributes]).
func (s *WakeOnLanServer) SetAttributes(patch specserver.Patch) error {
	values := patch.AttributeValues()
	return s.setAttributes(values)
}
