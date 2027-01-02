// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bluez

import "log/slog"

// Options configures [NewCentral] and [NewPeripheral]. The zero value is the
// radio on hci0, which must be there, logging to slog.Default().
type Options struct {
	// Adapter is the BlueZ adapter ("" is hci0).
	Adapter string
	// AwaitRadio opens the radio although the system bus, BlueZ or the
	// adapter is not there yet, as when a host and bluetoothd start
	// together; the radio is taken up when it appears. Until then a call that
	// needs it fails, and the radio's RadioErr says what is missing. Without
	// AwaitRadio the constructor fails, which shows a
	// wrong adapter name at once. A caller the system bus refuses
	// (AccessDenied) fails either way.
	AwaitRadio bool
	// Logger receives the radio's diagnostics; nil is slog.Default(). What
	// a radio repeats on its own — a registration after BlueZ released the
	// advertisement or after the adapter came back, a scan after the adapter
	// came back — is logged at Warn when BlueZ refuses it for the first time
	// and on each change of the error, and at Info once it held. A lost
	// connection to the system bus is logged at Warn once and the new one at
	// Info; the peripheral logs the adapter's Powered going false at Warn and
	// its return to true at Info.
	Logger *slog.Logger
}
