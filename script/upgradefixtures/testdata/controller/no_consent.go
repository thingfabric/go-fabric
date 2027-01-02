// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.23.0

package main

import (
	"context"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
)

// consent: the release keeps consents in memory only.
func consent(context.Context, *controller.Controller, *client.Node, *controllerExpectation) {}
