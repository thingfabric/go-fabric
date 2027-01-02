// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build linux

package bluez

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// reconnectFirst and reconnectMost pace the connection to the system bus
// after it was lost: the pause before the first try, doubling after each
// failure up to the maximum. They are the pauses of a registration the
// peripheral repeats.
const (
	reconnectFirst = readvertiseFirst
	reconnectMost  = readvertiseMax
)

// errBusLost is a call made while there is no connection to the system
// bus.
var errBusLost = errors.New("bluez: no connection to the system bus")

// busLost reports whether err says that the connection to the system bus is
// gone. What this process had registered with bluetoothd over it is gone too:
// bluetoothd holds a registration for the connection that made it.
func busLost(err error) bool {
	return errors.Is(err, errBusLost) || errors.Is(err, dbus.ErrClosed)
}

// lastingBus is a bus that outlives its connection, so a restart of the
// system bus does not end a radio. To the radio above it, a lost
// connection is the adapter leaving and a new one the adapter coming back,
// as the same signals BlueZ sends for it: both radios follow the adapter
// already, and have no second way to lose one.
//
// On a loss it delivers an InterfacesRemoved of the adapter and connects
// again with a growing pause. On a new connection it serves the exported
// objects again, reads BlueZ's objects until BlueZ answers, and delivers an
// InterfacesAdded of the adapter when it is among them; when it is not, or
// BlueZ announces it first, BlueZ's own signal is the one delivered. Calls
// made in between fail with errBusLost.
type lastingBus struct {
	dial    func(context.Context) (bus, error)
	adapter dbus.ObjectPath
	log     *slog.Logger
	// out delivers the signals; it is not buffered, and closed when the
	// work ended.
	out chan *dbus.Signal
	// life ends with Close.
	life context.Context //nolint:containedctx // the lifetime of the bus, ended by Close
	stop context.CancelFunc

	// mu guards the fields below.
	mu sync.Mutex
	// cur is the connection, nil while there is none.
	cur bus
	// epoch counts the connections.
	epoch uint64
	// missing is what keeps the radio from its adapter, nil while it is there.
	missing error
	exports map[exported]map[string]any
}

// exported names an interface this process serves.
type exported struct {
	path  dbus.ObjectPath
	iface string
}

var _ bus = (*lastingBus)(nil)

// busConfig is what openBus takes: dial makes a connection, adapter is the
// one the radio uses, and await opens the bus without it.
type busConfig struct {
	dial    func(context.Context) (bus, error)
	adapter dbus.ObjectPath
	log     *slog.Logger
	await   bool
}

// openBus connects to the system bus. With cfg.await, a bus that cannot be
// reached or does not have the adapter is no error: the lastingBus starts
// without a connection, as after a loss, and the adapter is delivered when it
// appears. A caller without the right to call BlueZ is refused either way:
// waiting does not give it the right.
func openBus(ctx context.Context, cfg busConfig) (*lastingBus, error) {
	cur, err := cfg.dial(ctx)
	if err == nil && cfg.await {
		if err = hasAdapter(ctx, cur, cfg.adapter); err != nil {
			_ = cur.Close()
			cur = nil
		}
	}
	if err != nil {
		if !cfg.await || ctx.Err() != nil || dbusName(err) == "org.freedesktop.DBus.Error.AccessDenied" {
			return nil, err
		}
		cur = nil
		cfg.log.Warn("bluez: no Bluetooth adapter yet, waiting for it", slog.String("adapter", string(cfg.adapter)), slog.Any("err", err))
	}
	life, stop := context.WithCancel(context.Background())
	b := &lastingBus{
		dial: cfg.dial, adapter: cfg.adapter, log: cfg.log, out: make(chan *dbus.Signal),
		life: life, stop: stop, cur: cur, missing: err, exports: map[exported]map[string]any{},
	}
	go b.run(cur) //nolint:contextcheck // the bus lives until Close, past the opening's ctx
	return b, nil
}

// hasAdapter is ErrNoAdapter when BlueZ on b does not have the adapter, or
// the error of the call that asked.
func hasAdapter(ctx context.Context, b bus, adapter dbus.ObjectPath) error {
	ctx, cancel := context.WithTimeout(ctx, objectsTimeout)
	defer cancel()
	objs, err := getManagedObjects(ctx, b)
	if err != nil {
		return err
	}
	return adapterIn(objs, adapter)
}

// run follows one connection after the other until Close.
func (b *lastingBus) run(cur bus) {
	defer close(b.out)
	if cur != nil {
		b.follow(cur, false)
	}
	for b.life.Err() == nil {
		if cur != nil {
			b.log.Warn("bluez: lost the connection to the system bus, connecting again")
			b.mu.Lock()
			b.cur, b.missing = nil, errBusLost
			b.mu.Unlock()
			_ = cur.Close()
			b.deliver(&dbus.Signal{Path: "/", Name: sigIfacesRemoved, Body: []any{b.adapter, []string{ifaceAdapter, ifaceGattManager, ifaceAdvertising}}})
		}
		if cur = b.reconnect(); cur != nil {
			b.follow(cur, true)
		}
	}
}

// reconnect makes a new connection, nil once the bus is closed.
func (b *lastingBus) reconnect() bus {
	for pause := reconnectFirst; ; pause = min(2*pause, reconnectMost) {
		if !b.sleep(pause) {
			return nil
		}
		ctx, cancel := context.WithTimeout(b.life, peripheralTimeout)
		cur, err := b.dial(ctx)
		cancel()
		if err == nil {
			if err = b.install(cur); err == nil {
				b.log.Info("bluez: connected to the system bus")
				return cur
			}
			_ = cur.Close()
		}
		b.miss(err)
		b.log.Debug("bluez: connecting to the system bus failed", slog.Any("err", err), slog.Duration("retry_in", pause))
	}
}

// install serves the exported objects on cur and makes it the connection.
func (b *lastingBus) install(cur bus) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.life.Err(); err != nil {
		return err
	}
	for e, methods := range b.exports {
		if err := cur.Export(e.path, e.iface, methods); err != nil {
			return err
		}
	}
	b.cur, b.missing = cur, ErrNoAdapter // until follow finds it
	b.epoch++
	return nil
}

// follow delivers cur's signals until cur is lost or the bus is closed;
// with announce it also delivers the adapter as added once BlueZ reports it.
func (b *lastingBus) follow(cur bus, announce bool) {
	var found chan *dbus.Signal
	ctx, cancel := context.WithCancel(b.life)
	defer cancel()
	if announce {
		found = make(chan *dbus.Signal, 1)
		go b.find(ctx, cur, found)
	}
	for {
		select {
		case <-b.life.Done():
			return
		case sig := <-found:
			b.miss(nil)
			b.deliver(sig)
			found = nil
		case sig, ok := <-cur.Signals():
			if !ok {
				return
			}
			if b.announces(sig) {
				cancel()
				found = nil
				b.miss(nil)
			} else if b.withdraws(sig) {
				b.miss(ErrNoAdapter)
			}
			b.deliver(sig)
		}
	}
}

// find reads BlueZ's objects until BlueZ answers, with a growing pause, and
// hands out the adapter as an InterfacesAdded. Nothing when it is not there:
// its own InterfacesAdded comes with it.
func (b *lastingBus) find(ctx context.Context, cur bus, found chan<- *dbus.Signal) {
	for pause := reconnectFirst; ; pause = min(2*pause, reconnectMost) {
		rctx, cancel := context.WithTimeout(ctx, objectsTimeout)
		objs, err := getManagedObjects(rctx, cur)
		cancel()
		if err == nil {
			if adapterIn(objs, b.adapter) == nil {
				found <- &dbus.Signal{Path: "/", Name: sigIfacesAdded, Body: []any{b.adapter, objs[b.adapter]}}
			}
			return
		}
		if busLost(err) || ctx.Err() != nil {
			return
		}
		b.miss(err)
		b.log.Debug("bluez: BlueZ does not answer yet", slog.Any("err", err), slog.Duration("retry_in", pause))
		t := time.NewTimer(pause)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return
		}
	}
}

// announces reports whether sig is BlueZ's InterfacesAdded of the adapter.
func (b *lastingBus) announces(sig *dbus.Signal) bool {
	path, ifaces, ok := addedInterfaces(sig)
	_, adapter := ifaces[ifaceAdapter]
	return ok && path == b.adapter && adapter
}

// withdraws reports whether sig is BlueZ's InterfacesRemoved of the adapter.
func (b *lastingBus) withdraws(sig *dbus.Signal) bool {
	var path dbus.ObjectPath
	var ifaces []string
	return sig.Name == sigIfacesRemoved && dbus.Store(sig.Body, &path, &ifaces) == nil && path == b.adapter && slices.Contains(ifaces, ifaceAdapter)
}

// miss records what keeps the radio from its adapter, nil for nothing.
func (b *lastingBus) miss(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.missing = err
}

// RadioErr implements bus.
func (b *lastingBus) RadioErr() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.life.Err() != nil {
		return errBusLost
	}
	return b.missing
}

// deliver hands sig to the radio, unless the bus is closed first.
func (b *lastingBus) deliver(sig *dbus.Signal) {
	select {
	case b.out <- sig:
	case <-b.life.Done():
	}
}

// sleep waits for d; false once the bus is closed.
func (b *lastingBus) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-b.life.Done():
		return false
	}
}

// connection is the present connection, errBusLost without one.
func (b *lastingBus) connection() (bus, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur == nil {
		return nil, errBusLost
	}
	return b.cur, nil
}

// Call implements bus.
func (b *lastingBus) Call(ctx context.Context, path dbus.ObjectPath, method string, args ...any) ([]any, error) {
	cur, err := b.connection()
	if err != nil {
		return nil, err
	}
	return cur.Call(ctx, path, method, args...)
}

// Signals implements bus.
func (b *lastingBus) Signals() <-chan *dbus.Signal { return b.out }

// Export implements bus: what is exported is served on every later
// connection as well, so without one it is no error.
func (b *lastingBus) Export(path dbus.ObjectPath, iface string, methods map[string]any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur != nil {
		if err := b.cur.Export(path, iface, methods); err != nil {
			return err
		}
	}
	if methods == nil {
		delete(b.exports, exported{path, iface})
	} else {
		b.exports[exported{path, iface}] = methods
	}
	return nil
}

// Emit implements bus.
func (b *lastingBus) Emit(path dbus.ObjectPath, name string, values ...any) error {
	cur, err := b.connection()
	if err != nil {
		return err
	}
	return cur.Emit(path, name, values...)
}

// NameOwner implements bus.
func (b *lastingBus) NameOwner(ctx context.Context, name string) (string, error) {
	cur, err := b.connection()
	if err != nil {
		return "", err
	}
	return cur.NameOwner(ctx, name)
}

// Epoch implements bus.
func (b *lastingBus) Epoch() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.epoch
}

// Close implements bus: no connection is made after it. It does not wait for
// one that is being made; that one is closed as soon as it stands.
func (b *lastingBus) Close() error {
	b.mu.Lock()
	b.stop()
	cur := b.cur
	b.mu.Unlock()
	if cur == nil {
		return nil
	}
	return cur.Close()
}
