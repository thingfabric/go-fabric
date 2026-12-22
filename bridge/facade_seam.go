// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import "thingfabric.dev/go-fabric/internal/facadeseam"

func init() {
	facadeseam.OwnFabricState = func(b *Bridge) { b.fabricStateByNode.Store(true) }
}
