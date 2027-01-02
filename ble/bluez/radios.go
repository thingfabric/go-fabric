// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bluez

import (
	"errors"
	"io"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/ble"
)

// The two radios are declared here, without a build tag, so code that
// names them — a field, a constructor variable, a deferred Close — builds
// on every platform; their bodies are Linux's.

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

// Close stops the central; see [Central]. It is nil-safe: a nil *Central,
// or a zero Central, closes nothing and returns nil, so a deferred Close
// after a failed [NewCentral] needs no check of its own.
func (c *Central) Close() error {
	if c == nil || c.central == nil {
		return nil
	}
	return c.central.Close()
}

// Close stops the peripheral; see [Peripheral]. It is nil-safe like
// [Central.Close].
func (p *Peripheral) Close() error {
	if p == nil || p.peripheral == nil {
		return nil
	}
	return p.peripheral.Close()
}

// RadioErr is nil while the radio's BlueZ adapter is there, and what is missing
// while it is not: the system bus or BlueZ, by the error of the last attempt, or
// the adapter, by [ErrNoAdapter]. The radio waits for it and takes it up when it
// appears ([Options].AwaitRadio, or after a loss), so the error is for a status
// page and ends nothing. It asks nobody and returns at once. An adapter that is
// there and switched off counts as there. A closed radio, and a nil or zero one,
// has an error too.
func (c *Central) RadioErr() error {
	if c == nil || c.central == nil {
		return errNoRadio
	}
	return c.radioErr()
}

// RadioErr is [Central.RadioErr] of the peripheral's adapter.
func (p *Peripheral) RadioErr() error {
	if p == nil || p.peripheral == nil {
		return errNoRadio
	}
	return p.radioErr()
}

// errNoRadio is RadioErr of a value no constructor made.
var errNoRadio = errors.New("bluez: no radio was opened")
