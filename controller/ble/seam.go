// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package ble

import (
	"context"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
)

// The exchange manager's release without its wait
// (internal/exchangeseam.ReleaseManager, form V), asserted once here: this
// package imports client/exchange, so its init has run. [Channel.close]
// releases the manager, then the BTP session and the GATT connection, and
// only then waits for the manager's handlers.
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var releaseManager = exchangeseam.ReleaseManager.(func(*exchange.Manager, context.Context))
