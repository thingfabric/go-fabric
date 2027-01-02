// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.51.0

package main

import "thingfabric.dev/go-fabric/store"

func namedGroup(name string) (g store.GroupTableEntry) {
	g.GroupName = &name
	return g
}

func groupName(g store.GroupTableEntry) string {
	if g.GroupName == nil {
		return ""
	}
	return *g.GroupName
}
