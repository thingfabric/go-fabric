// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build linux

package wpasupplicant

import (
	"context"
	"fmt"

	"github.com/godbus/dbus/v5"
)

// systemBus is the bus over godbus's system-bus connection.
type systemBus struct {
	conn    *dbus.Conn
	signals chan *dbus.Signal
}

// dialSystemBus connects to the system bus. It subscribes to nothing yet:
// the driver's Watch names the one interface object it follows.
func dialSystemBus() (bus, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("wpasupplicant: connect to the system bus: %w", err)
	}
	b := &systemBus{conn: conn, signals: make(chan *dbus.Signal, 256)}
	conn.Signal(b.signals)
	return b, nil
}

// Watch adds watchRules' match rules — what godbus's AddMatchSignal sends,
// the rule written out.
func (b *systemBus) Watch(ctx context.Context, iface dbus.ObjectPath) error {
	return b.match(ctx, watchRules(iface))
}

func (b *systemBus) WatchService(ctx context.Context) error { return b.match(ctx, serviceRules()) }

func (b *systemBus) match(ctx context.Context, rules []string) error {
	for _, rule := range rules {
		if err := b.conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.AddMatch", 0, rule).Store(); err != nil {
			return fmt.Errorf("wpasupplicant: org.freedesktop.DBus.AddMatch: %w", err)
		}
	}
	return nil
}

// Process asks the bus daemon for its id, which a daemon that started anew does not
// share, and for the service's owner.
func (b *systemBus) Process(ctx context.Context) (p process, err error) {
	daemon := b.conn.BusObject()
	if err := daemon.CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, service).Store(&p.name); err != nil {
		return process{}, err
	}
	if err := daemon.CallWithContext(ctx, "org.freedesktop.DBus.GetId", 0).Store(&p.busID); err != nil {
		return process{}, err
	}
	return p, nil
}

func (b *systemBus) Call(ctx context.Context, dest string, path dbus.ObjectPath, method string, args ...any) ([]any, error) {
	call := b.conn.Object(dest, path).CallWithContext(ctx, method, 0, args...)
	if call.Err != nil {
		return nil, call.Err
	}
	return call.Body, nil
}

func (b *systemBus) Signals() <-chan *dbus.Signal { return b.signals }

func (b *systemBus) Close() error { return b.conn.Close() }
