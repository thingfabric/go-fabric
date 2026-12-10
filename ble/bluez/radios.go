// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bluez

import (
	"io"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/ble"
)

// The two radios are declared here, without a build tag, so code that
// names them — a field, a constructor variable, a deferred Close — builds
// on every platform; their bodies are Linux's (review #44, in the form of
// #158).

// Central is the commissioner's [ble.Central] on a BlueZ adapter, from
// [NewCentral]. Its Close stops the central's connections and releases the
// system bus; no scan callback and no C2 subscriber runs after Close
// returned, and neither may call it.
type Central struct{ *central }

// Peripheral is the node's [contract.GATTPeripheral] on a BlueZ adapter,
// from [NewPeripheral]. Its Close ends the service's Serve, unregisters a
// service that is registered but not served, withdraws the advertisement
// and releases the system bus.
type Peripheral struct{ *peripheral }

var (
	_ ble.Central             = (*Central)(nil)
	_ io.Closer               = (*Central)(nil)
	_ contract.GATTPeripheral = (*Peripheral)(nil)
	_ io.Closer               = (*Peripheral)(nil)
)
