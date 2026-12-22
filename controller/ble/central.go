// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package ble

import (
	"context"
	"time"
)

// Peripheral is a BLE peripheral as the platform names it — matter.js
// BlePeripheral (packages/protocol/src/common/BleScanner.ts:37-39).
type Peripheral struct {
	// Address is the platform's address of the peripheral (a MAC address
	// under BlueZ).
	Address string
}

// Central is what a platform BLE stack offers the commissioner: the scan
// of Matter advertisements — matter.js BleScannerClient
// (common/BleScanner.ts:41-64) — and the GATT connection to one peripheral.
// Implementations: the BlueZ module (phase 13) and ble/bletest.
type Central interface {
	// SetDiscoveryCallback installs the receiver of every advertisement
	// of the Matter service: the peripheral and the service data of the
	// Matter service UUID (btp.ServiceUUID).
	SetDiscoveryCallback(func(p Peripheral, serviceData []byte))
	// StartScanning starts the scan. It is also called while a scan runs, for
	// the radio that stopped unasked and starts again only on a call
	// (common/BleScanner.ts:184-186).
	StartScanning(ctx context.Context) error
	// StopScanning stops the scan.
	StopScanning(ctx context.Context) error
	// Connect opens a GATT connection to the peripheral and resolves the
	// Matter service's C1, C2 and C3 characteristics.
	Connect(ctx context.Context, p Peripheral) (Connection, error)
}

// Reachability is a [Central] whose peripherals can go out of reach after it
// reported them, as when the proxy that heard one is gone
// (common/BleScanner.ts:46-52). With a Central that lacks it, every peripheral
// found counts as reachable.
type Reachability interface {
	IsPeripheralReachable(address string) bool
}

// ListeningClock is a [Central] that reports how long it listened: its radio
// was scanning and no advertisement it heard was withheld
// (common/BleScanner.ts:54-63). Only against that clock does a record's age
// show a silent device.
type ListeningClock interface {
	// ListeningTime is the total time listened so far.
	ListeningTime() time.Duration
}

// MTUExchange is a [Connection] whose platform reports the ATT_MTU
// exchange after the connection opens — noble leaves the MTU unknown
// until its "mtu" event (matter.js NobleBleChannel.ts:522-528 at
// effbe2151). ATTMTUExchanged is closed once the exchange landed and
// [Connection.ATTMTU] reports it; [Dial] waits for it up to
// [ATTMTUSettleTimeout] instead of sizing the BTP segment at the minimum.
// A Connection without it that reports 0 gets the minimum at once.
type MTUExchange interface {
	ATTMTUExchanged() <-chan struct{}
}

// Connection is a GATT connection to one peripheral's Matter service.
type Connection interface {
	// ATTMTU is the negotiated ATT_MTU; 0 when still unknown, which
	// selects the minimum BTP segment size (NobleBleChannel.ts:681-683).
	ATTMTU() int
	// WriteC1 writes C1 (a write with response). A write that fails
	// because the peripheral is gone returns an error wrapping
	// btp.ErrDisconnected (NobleBleChannel.ts:780-789). It must not
	// deliver C2 data on the calling goroutine.
	WriteC1(ctx context.Context, data []byte) error
	// SubscribeC2 subscribes to C2's indications; on receives each one,
	// in order, on a goroutine of the implementation's.
	SubscribeC2(ctx context.Context, on func(data []byte)) error
	// UnsubscribeC2 ends the subscription and with it, from the GATT client's
	// side, the BTP session (§4.19.4.10, NobleBleChannel.ts:571-574).
	UnsubscribeC2(ctx context.Context) error
	// ReadC3 reads the additional commissioning data; an error when the
	// peripheral has none.
	ReadC3(ctx context.Context) ([]byte, error)
	// Disconnect drops the GATT connection.
	Disconnect() error
	// Disconnected is closed when the connection is gone, from either side.
	Disconnected() <-chan struct{}
}
