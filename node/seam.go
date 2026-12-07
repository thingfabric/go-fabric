// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/internal/coreseam"
	"thingfabric.dev/go-fabric/internal/nodeseam"
)

// setSpecificationVersion is cluster/core's hook (internal/coreseam, form
// V), asserted once here: node imports cluster/core, so its init has run.
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var setSpecificationVersion = coreseam.SetSpecificationVersion.(func(*core.BasicInformation, uint32))

func init() {
	nodeseam.UseSpecificationVersion = func(cfg any, version uint32) bool {
		c, ok := cfg.(*Config)
		if !ok || c == nil {
			return false
		}
		c.specificationVersion = version
		return true
	}
}
