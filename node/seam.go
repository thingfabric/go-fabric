// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"thingfabric.dev/go-fabric/internal/nodeseam"
)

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
