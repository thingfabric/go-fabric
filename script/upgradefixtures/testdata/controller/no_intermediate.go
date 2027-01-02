// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.23.0 v0.36.1 v0.37.0

package main

import "thingfabric.dev/go-fabric/controller"

// configureCA: the release's controller has no setting for an intermediate CA.
func configureCA(*controller.Config) {}
