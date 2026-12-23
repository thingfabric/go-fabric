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
	// StartScanning must bear repeated calls: the scanner makes one at each
	// change (common/BleScanner.ts:184-186).
	StartScanning(ctx context.Context) error
	// StopScanning stops the scan.
	StopScanning(ctx context.Context) error
	// Connect opens a GATT connection to the peripheral and resolves the
	// Matter service's C1, C2 and C3 characteristics. [Dial] calls it again
	// after a failure, unless the error is marked with [NotRetried]: for the
	// central's own time-outs, a peripheral without C1 and C2, and one that
	// is connected or being connected already (NobleBleChannel.ts:166-179,
	// NobleBleChannel.ts:203-232, NobleBleChannel.ts:437-440 at effbe2151).
	Connect(ctx context.Context, p Peripheral) (Connection, error)
}

// Reachability is for a [Central] of remote radios, a proxy's for instance:
// the scanner asks it before it offers a peripheral it knows
// (common/BleScanner.ts:46-52). Without it a known peripheral is offered.
type Reachability interface {
	IsPeripheralReachable(address string) bool
}

// ListeningClock is a [Central] with a clock of its own that stops while the
// radio cannot hear or a report is held back (common/BleScanner.ts:54-63). The
// scanner needs it to tell a silent device from a deaf radio.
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
	// UnsubscribeC2 is the client's way to close the session (§4.19.4.10,
	// NobleBleChannel.ts:573-576).
	UnsubscribeC2(ctx context.Context) error
	// ReadC3 reads the additional commissioning data; an error when the
	// peripheral has none.
	ReadC3(ctx context.Context) ([]byte, error)
	// Disconnect drops the GATT connection.
	Disconnect() error
	// Disconnected is closed when the connection is gone, from either side.
	// After a failed attempt [Dial] waits for it before it connects again.
	Disconnected() <-chan struct{}
}
