// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build !linux

package bluez

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
)

// NewPeripheral returns [ErrUnsupported]: BlueZ is Linux's (ADR 0024
// decision 6 keeps macOS and Windows out while they need cgo).
func NewPeripheral(context.Context, string) (contract.GATTPeripheral, error) {
	return nil, ErrUnsupported
}

// NewPeripheralWithOptions returns [ErrUnsupported], as [NewPeripheral].
func NewPeripheralWithOptions(context.Context, PeripheralOptions) (contract.GATTPeripheral, error) {
	return nil, ErrUnsupported
}
