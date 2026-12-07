// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"context"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/internal/coreseam"
	"thingfabric.dev/go-fabric/internal/facadeseam"
	"thingfabric.dev/go-fabric/internal/nodeseam"
)

// setSpecificationVersion is cluster/core's hook (internal/coreseam, form
// V), asserted once here: node imports cluster/core, so its init has run.
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var setSpecificationVersion = coreseam.SetSpecificationVersion.(func(*core.BasicInformation, uint32))

// The facade's setters of cluster/core and bridge (internal/facadeseam,
// form V), asserted once here: node imports both, so their inits have run.
//
//nolint:errcheck,forcetypeassert // a setter of the wrong type is a build defect: it panics at initialisation, by design
var (
	setOwedFabricEvent = facadeseam.SetOwedFabricEvent.(func(*core.OperationalCredentials, func(ctx context.Context, hooks, ack func(context.Context))))
	ownFabricState     = facadeseam.OwnFabricState.(func(*bridge.Bridge))
)

func init() {
	nodeseam.UseSpecificationVersion = func(c *Config, version uint32) { c.specificationVersion = version }
}
