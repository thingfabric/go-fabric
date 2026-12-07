// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import "thingfabric.dev/go-fabric/internal/facadeseam"

func init() {
	facadeseam.OwnFabricState = func(bridge any) bool {
		b, ok := bridge.(*Bridge)
		if !ok || b == nil {
			return false
		}
		b.fabricStateByNode.Store(true)
		return true
	}
}
