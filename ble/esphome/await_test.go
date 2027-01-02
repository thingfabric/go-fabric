// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package esphome_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/ble/esphome"
	"thingfabric.dev/go-fabric/ble/esphome/esphometest"
	"thingfabric.dev/go-fabric/client/discovery"
)

// warnings counts the records at Warn and above.
type warnings struct {
	slog.Handler
	mu sync.Mutex
	n  int
}

func (w *warnings) Enabled(context.Context, slog.Level) bool { return true }

func (w *warnings) Handle(_ context.Context, r slog.Record) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.Level >= slog.LevelWarn {
		w.n++
	}
	return nil
}

func (w *warnings) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.n
}

// TestAwaitRadio: a central opened before its proxy answers takes it up when
// it does; without the option it is an error.
func TestAwaitRadio(t *testing.T) {
	p := peripheral("C0:FF:EE:00:0A:01")
	f := fake(t, esphometest.Options{}, p)
	var up atomic.Bool
	opts := esphome.Options{Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		if !up.Load() {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	}}
	if _, err := esphome.NewCentral(t.Context(), []esphome.Proxy{{Addr: f.Addr()}}, opts); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("without AwaitRadio = %v, want the dial's error", err)
	}
	opts.AwaitRadio = true
	c := central(t, opts, esphome.Proxy{Addr: f.Addr()})
	if err := c.RadioErr(); !errors.Is(err, esphome.ErrProxyUnavailable) || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("RadioErr before the proxy answers = %v, want the dial's error", err)
	}
	up.Store(true)
	scanFor(t, c, p.Address)
	if err := c.RadioErr(); err != nil {
		t.Errorf("RadioErr once the proxy is there = %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.RadioErr(); err == nil {
		t.Error("RadioErr of a closed central = nil")
	}
}

// nothingFound is a network no proxy announces itself on.
type nothingFound struct{}

func (nothingFound) Browse(context.Context, string) ([]discovery.Instance, error) {
	return nil, nil
}

// TestRadioErrWithoutAProxy: a proxy that goes takes the radio with it, and a
// central that has discovered none yet says so.
func TestRadioErrWithoutAProxy(t *testing.T) {
	f := fake(t, esphometest.Options{}, peripheral("C0:FF:EE:00:0A:02"))
	c := central(t, esphome.Options{}, esphome.Proxy{Addr: f.Addr()})
	if err := c.RadioErr(); err != nil {
		t.Fatalf("RadioErr with a proxy = %v", err)
	}
	f.Close()
	eventually(t, "the proxy counts as lost", func() bool { return errors.Is(c.RadioErr(), esphome.ErrProxyUnavailable) })

	c = central(t, esphome.Options{AwaitRadio: true, Discover: &esphome.DiscoverOptions{Browser: nothingFound{}}})
	if err := c.RadioErr(); !errors.Is(err, esphome.ErrNoProxies) {
		t.Errorf("RadioErr with no proxy discovered = %v, want ErrNoProxies", err)
	}
}

// TestAnAbsentProxyIsLoggedOnce: a proxy that stays away is one warning, not
// one per attempt, although each attempt leaves from another local port; what
// keeps it away changing is another one.
func TestAnAbsentProxyIsLoggedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var dials atomic.Int64
		var reason atomic.Value
		reason.Store(error(syscall.ECONNRESET))
		w := &warnings{}
		c, err := esphome.NewCentral(t.Context(), []esphome.Proxy{{Addr: "192.0.2.1"}}, esphome.Options{
			AwaitRadio: true, Logger: slog.New(w),
			Dial: func(context.Context, string, string) (net.Conn, error) {
				n := int(dials.Add(1))
				return nil, &net.OpError{
					Op: "read", Net: "tcp", Err: reason.Load().(error),
					Source: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 9), Port: 40000 + n}, Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 6053},
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		time.Sleep(20 * time.Minute)
		if n := dials.Load(); n < 20 || n > 40 {
			t.Errorf("%d dials in twenty minutes, want about one a minute", n)
		}
		if n := w.count(); n != 1 {
			t.Errorf("%d warnings for one reason, want 1", n)
		}
		reason.Store(error(syscall.EHOSTUNREACH))
		time.Sleep(20 * time.Minute)
		if n := w.count(); n != 2 {
			t.Errorf("%d warnings for two reasons, want 2", n)
		}
	})
}
