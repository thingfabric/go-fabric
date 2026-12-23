// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
)

// pathValues is a memory with the paths one test notifies on.
type pathValues struct {
	mem   *valueMemory
	paths []im.ConcreteAttributePath
}

func newPathValues(ep *endpointpkg.Endpoint, paths []im.ConcreteAttributePath) pathValues {
	mem := newValueMemory(ep)
	mem.cover(paths)
	return pathValues{mem: mem, paths: paths}
}

func (v pathValues) changed() []im.ConcreteAttributePath { return v.mem.changed(v.paths) }
