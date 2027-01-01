// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.8.4 v0.12.0 v0.22.2 v0.23.0 v0.24.0 v0.39.0 v0.45.0

package main

import "thingfabric.dev/go-fabric/store"

func namedGroup(name string) store.GroupTableEntry { return store.GroupTableEntry{GroupName: name} }

func groupName(g store.GroupTableEntry) string { return g.GroupName }
