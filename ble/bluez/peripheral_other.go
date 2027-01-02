// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !linux

package bluez

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
)

// NewPeripheral returns [ErrUnsupported]: BlueZ is Linux's (ADR 0024
// decision 6 keeps macOS and Windows out while they need cgo).
func NewPeripheral(context.Context, Options) (*Peripheral, error) {
	return nil, ErrUnsupported
}

// peripheral is the peripheral's body off Linux: there is none to construct, so
// every method that can fail answers [ErrUnsupported]. It exists so
// [Peripheral] has its method set on every platform.
type peripheral struct{}

func (*peripheral) Advertise(context.Context, contract.BLEAdvertisement) error {
	return ErrUnsupported
}

func (*peripheral) StopAdvertising(context.Context) error { return ErrUnsupported }

func (*peripheral) RegisterService(context.Context, []byte) (contract.GATTService, error) {
	return nil, ErrUnsupported
}

func (*peripheral) Close() error { return nil }

func (*peripheral) radioErr() error { return ErrUnsupported }
