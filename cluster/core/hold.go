// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import "thingfabric.dev/go-fabric/cluster"

// endHold ends st, once every lock a listener may need is free, and tells what
// was stored in it; nil is none.
func endHold(st *cluster.Storing) {
	if st != nil {
		st.Unlock()
	}
}
