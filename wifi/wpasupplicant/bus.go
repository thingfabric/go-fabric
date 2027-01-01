// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package wpasupplicant

import (
	"context"

	"github.com/godbus/dbus/v5"
)

// bus is the seam around the system bus: a method call on a
// fi.w1.wpa_supplicant1 object, the service's signals, and closing. The
// driver speaks only through it, so a test drives it over an in-process
// bus that plays wpa_supplicant.
type bus interface {
	// Call calls method (interface.member) on the object at path of dest and
	// returns the reply's body. dest is wpa_supplicant's name, which the bus
	// starts the service for when it is activatable, or one process's unique
	// name, which reaches that process or nothing.
	Call(ctx context.Context, dest string, path dbus.ObjectPath, method string, args ...any) ([]any, error)
	// Signals delivers the signals WatchService and Watch subscribed to, in
	// order; the channel closes when the connection to the bus is lost.
	Signals() <-chan *dbus.Signal
	// Watch subscribes to the signals of the interface object at iface —
	// its ScanDone and the PropertiesChanged of its
	// fi.w1.wpa_supplicant1.Interface properties, the rules of
	// [watchRules] — and to nothing else of the service.
	Watch(ctx context.Context, iface dbus.ObjectPath) error
	// WatchService subscribes to what ends the driver's hold on the service,
	// the rules of [serviceRules].
	WatchService(ctx context.Context) error
	// Process is the wpa_supplicant that runs now; an error when none does.
	Process(ctx context.Context) (process, error)
	// Close releases the bus.
	Close() error
}

// watchRules are the match rules ([bus.Watch]) of the one interface the
// driver follows: its ScanDone, and the PropertiesChanged of its
// fi.w1.wpa_supplicant1.Interface properties (arg0, the interface name).
// A rule on the whole /fi/w1/wpa_supplicant1 namespace would carry every
// BSS's and every network's property change over the bus connection into
// the run loop, only to be dropped by path there — in bulk during a scan
// in a dense environment, the moment the hand-over's drain by length
// relies on the signal channel not overflowing ([Driver.run]).
func watchRules(iface dbus.ObjectPath) []string {
	return []string{
		"type='signal',sender='" + service + "',interface='" + ifaceInterface + "',member='ScanDone',path='" + string(iface) + "'",
		"type='signal',sender='" + service + "',interface='" + ifaceProperties + "',member='PropertiesChanged',path='" + string(iface) + "',arg0='" + ifaceInterface + "'",
	}
}

// serviceRules are the match rules for the end of a session: wpa_supplicant's name
// changing hands, and wpa_supplicant letting go of an interface.
func serviceRules() []string {
	return []string{
		"type='signal',sender='org.freedesktop.DBus',interface='org.freedesktop.DBus',member='NameOwnerChanged',path='/org/freedesktop/DBus',arg0='" + service + "'",
		"type='signal',sender='" + service + "',interface='" + ifaceRoot + "',member='InterfaceRemoved',path='" + string(rootPath) + "'",
	}
}
