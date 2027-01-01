// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.45.0 v0.51.0

package main

import "thingfabric.dev/go-fabric/controller"

func configureCA(cfg *controller.Config) { cfg.IntermediateCA = variant() == "intermediate" }
