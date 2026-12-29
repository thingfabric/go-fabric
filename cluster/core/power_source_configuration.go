// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"fmt"
	"slices"
	"sync"

	pscfgdef "thingfabric.dev/go-fabric/cluster/spec/powersourceconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// PowerSourceConfigurationMaxSources is the most endpoints Sources lists:
// connectedhomeip's kMaxPowerSources
// (src/app/clusters/power-source-configuration-server/
// power-source-configuration-server.cpp:41 at the harness pin
// 043d5633caf595cf69465d9fe9ae69d58b729ab9), the definition's "max 6".
const PowerSourceConfigurationMaxSources = 6

// PowerSourceConfiguration is a PowerSourceConfiguration (0x002E) server:
// the generated server whose one attribute, Sources, lists the endpoints
// of the node's PowerSource clusters in priority order.
//
// Mirrors matter.js packages/node/src/behaviors/power-source-configuration/
// PowerSourceConfigurationServer.ts:14, `export class
// PowerSourceConfigurationServer extends PowerSourceConfigurationBehavior
// {}`: no server logic. The list is the host's. connectedhomeip computes
// it on every read from the enabled endpoints that carry PowerSource,
// takes at most kMaxPowerSources of them and orders them by their
// PowerSource Order (power-source-configuration-server.cpp Read :65-90);
// a host here hands the ordered list over and the server keeps the first
// six, as chip's loop stops at six (:72-73).
type PowerSourceConfiguration struct {
	*specserver.Server

	// mu guards provider.
	mu       sync.RWMutex
	provider func(context.Context) []datatype.EndpointNumber
}

// PowerSourceConfigurationConfig is a PowerSourceConfiguration server's
// configuration.
type PowerSourceConfigurationConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Sources holds the PowerSource endpoint ids in priority order (the
	// first is the most preferred); entries past the sixth are dropped.
	// [PowerSourceConfiguration.SetSourcesProvider] answers it instead
	// once the topology is known.
	Sources []datatype.EndpointNumber
}

// NewPowerSourceConfiguration builds the server with Sources holding
// cfg.Sources.
func NewPowerSourceConfiguration(cfg PowerSourceConfigurationConfig) (*PowerSourceConfiguration, error) {
	if err := versiondef.Check(cfg.Version, "core.PowerSourceConfigurationConfig"); err != nil {
		return nil, err
	}
	sources := cfg.Sources
	p := &PowerSourceConfiguration{}
	srv, err := specserver.New(pscfgdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{
		Source: pscfgSource{p},
		Initial: map[datatype.AttributeID]any{
			pscfgdef.AttrSources: boundSources(sources),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("core: PowerSourceConfiguration: %w", err)
	}
	p.Server = srv
	return p, nil
}

// SetSourcesProvider makes Sources read fn on every read, in place of the
// list given at construction — the way connectedhomeip derives it from
// the endpoints at read time (power-source-configuration-server.cpp:65-90), for a host whose PowerSource
// endpoints are numbered only once its topology is assembled. A nil fn
// restores the constructed list. fn gets the read's context, with its
// cancellation.
func (p *PowerSourceConfiguration) SetSourcesProvider(fn func(ctx context.Context) []datatype.EndpointNumber) {
	p.mu.Lock()
	p.provider = fn
	p.mu.Unlock()
}

// boundSources keeps the first [PowerSourceConfigurationMaxSources]
// entries of sources, as a fresh slice.
func boundSources(sources []datatype.EndpointNumber) []datatype.EndpointNumber {
	if len(sources) > PowerSourceConfigurationMaxSources {
		sources = sources[:PowerSourceConfigurationMaxSources]
	}
	if sources == nil {
		return []datatype.EndpointNumber{}
	}
	return slices.Clone(sources)
}

// pscfgSource answers Sources from the provider when one is set.
type pscfgSource struct{ p *PowerSourceConfiguration }

// MatterAttribute implements [specserver.Source].
func (s pscfgSource) MatterAttribute(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != pscfgdef.AttrSources {
		return nil, false
	}
	s.p.mu.RLock()
	fn := s.p.provider
	s.p.mu.RUnlock()
	if fn == nil {
		return nil, false
	}
	return boundSources(fn(ctx)), true
}
