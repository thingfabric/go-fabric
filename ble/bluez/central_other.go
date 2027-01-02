// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !linux

package bluez

import (
	"context"

	"thingfabric.dev/go-fabric/controller/ble"
)

// NewCentral returns [ErrUnsupported]: BlueZ is Linux's (ADR 0024
// decision 6 keeps macOS and Windows out while they need cgo).
func NewCentral(context.Context, Options) (*Central, error) { return nil, ErrUnsupported }

// central is the central's body off Linux: there is none to construct, so
// every method that can fail answers [ErrUnsupported]. It exists so
// [Central] has its method set on every platform.
type central struct{}

func (*central) SetDiscoveryCallback(func(ble.Peripheral, []byte)) {}

func (*central) StartScanning(context.Context) error { return ErrUnsupported }

func (*central) StopScanning(context.Context) error { return ErrUnsupported }

func (*central) Connect(context.Context, ble.Peripheral) (ble.Connection, error) {
	return nil, ErrUnsupported
}

func (*central) Close() error { return nil }

func (*central) radioErr() error { return ErrUnsupported }
