// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package wpasupplicant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"thingfabric.dev/go-fabric/contract"
)

const hostNetwork = dbus.ObjectPath("/fi/w1/wpa_supplicant1/Interfaces/0/Networks/7")

// leave is DisconnectNetwork as the node finds it on its driver.
func leave(ctx context.Context, t *testing.T, d any) error {
	t.Helper()
	dc, ok := d.(contract.WiFiDisconnector)
	if !ok {
		t.Fatal("the driver is no contract.WiFiDisconnector")
	}
	return dc.DisconnectNetwork(ctx)
}

// listed is the networks wpa_supplicant holds.
func (b *fakeBus) listed() []dbus.ObjectPath {
	b.mu.Lock()
	defer b.mu.Unlock()
	l, _ := b.props["Networks"].Value().([]dbus.ObjectPath)
	return slices.Clone(l)
}

// joinedDriver is a driver that joined "lab" on a wpa_supplicant with a network
// of the host's.
func joinedDriver(t *testing.T) (*Driver, *fakeBus, *syncBuffer) {
	t.Helper()
	b := newFakeBus()
	b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{hostNetwork})
	b.networks[hostNetwork] = map[string]dbus.Variant{"ssid": dbus.MakeVariant(`"host"`)}
	b.networks[fakeNetwork] = map[string]dbus.Variant{"ssid": dbus.MakeVariant(`"lab"`)}
	d, logs := startDriver(t, b, Options{})
	if status, debug, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status != statusSuccess {
		t.Fatalf("ConnectNetwork = %d %q", status, debug)
	}
	return d, b, logs
}

// TestDisconnectRemovesTheNetworkItJoined: the network the driver joined goes
// from wpa_supplicant, once, and the host's stays.
func TestDisconnectRemovesTheNetworkItJoined(t *testing.T) {
	t.Parallel()
	d, b, logs := joinedDriver(t)
	for range 2 {
		if err := leave(t.Context(), t, d); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := b.removed(); n != 1 || !slices.Equal(b.listed(), []dbus.ObjectPath{hostNetwork}) {
		t.Errorf("%d removals, networks %v; want one and the host's alone", n, b.listed())
	}
	if strings.Contains(logs.String(), testCredential) {
		t.Error("the credential is in the log")
	}
}

// TestDisconnectSparesWhatItDidNotJoin: without a join of the driver's, after a
// join that failed, and when the path of its network names another one now —
// wpa_supplicant started anew —, nothing of the host's is removed.
func TestDisconnectSparesWhatItDidNotJoin(t *testing.T) {
	t.Parallel()
	t.Run("no join", func(t *testing.T) {
		t.Parallel()
		b := newFakeBus()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{hostNetwork})
		b.props["CurrentNetwork"] = dbus.MakeVariant(hostNetwork)
		d, _ := startDriver(t, b, Options{})
		if err := leave(t.Context(), t, d); err != nil || len(b.listed()) != 1 {
			t.Errorf("%v, networks %v", err, b.listed())
		}
	})
	t.Run("a failed join", func(t *testing.T) {
		t.Parallel()
		b := newFakeBus()
		b.props["Networks"] = dbus.MakeVariant([]dbus.ObjectPath{hostNetwork})
		b.props["CurrentNetwork"] = dbus.MakeVariant(hostNetwork)
		b.onSelect = func(b *fakeBus, n int) {
			if n == 1 {
				b.setStateLocked("associating")
				b.setStateLocked(stateDisconnected)
			}
		}
		d, _ := startDriver(t, b, Options{})
		if status, _, _ := d.ConnectNetwork(t.Context(), []byte("lab"), []byte(testCredential)); status == statusSuccess {
			t.Fatal("the join succeeded")
		}
		if err := leave(t.Context(), t, d); err != nil || !slices.Equal(b.listed(), []dbus.ObjectPath{hostNetwork}) {
			t.Errorf("%v, networks %v", err, b.listed())
		}
	})
	t.Run("the path names another network", func(t *testing.T) {
		t.Parallel()
		d, b, _ := joinedDriver(t)
		b.mu.Lock()
		b.networks[fakeNetwork] = map[string]dbus.Variant{"ssid": dbus.MakeVariant(`"host too"`)}
		b.mu.Unlock()
		if err := leave(t.Context(), t, d); err != nil {
			t.Error(err)
		}
		if n, _ := b.removed(); n != 0 {
			t.Errorf("%d removals of a network that is not the driver's", n)
		}
	})
}

// TestDisconnectThatFailsIsTriedAgain: a refused removal is the error, without
// the credential, and the next call — or Close — removes the network.
func TestDisconnectThatFailsIsTriedAgain(t *testing.T) {
	t.Parallel()
	d, b, _ := joinedDriver(t)
	const remove = ifaceInterface + ".RemoveNetwork"
	b.mu.Lock()
	b.fail[remove] = dbus.Error{Name: "fi.w1.wpa_supplicant1.UnknownError", Body: []any{testCredential}}
	b.mu.Unlock()
	if err := leave(t.Context(), t, d); err == nil || strings.Contains(err.Error(), testCredential) {
		t.Fatalf("a refused removal: %v", err)
	}
	b.mu.Lock()
	delete(b.fail, remove)
	b.mu.Unlock()
	if err := leave(t.Context(), t, d); err != nil || !slices.Equal(b.listed(), []dbus.ObjectPath{hostNetwork}) {
		t.Errorf("the second call: %v, networks %v", err, b.listed())
	}
}

// TestDisconnectWaitsForTheJoin: a join that runs has the radio; the disconnect
// waits for its end, or its own context's, and removes what it joined.
func TestDisconnectWaitsForTheJoin(t *testing.T) {
	t.Parallel()
	b := newFakeBus()
	b.onSelect = func(b *fakeBus, _ int) { b.setStateLocked("associating") }
	d, _ := startDriver(t, b, Options{})
	joined := make(chan uint8, 1)
	go func() {
		status, _, _ := d.ConnectNetwork(context.Background(), []byte("lab"), []byte(testCredential))
		joined <- status
	}()
	<-b.selected
	short, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if err := leave(short, t, d); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("beside a join, with a context that ends: %v", err)
	}
	left := make(chan error, 1)
	go func() { left <- leave(context.Background(), t, d) }()
	b.setState(stateCompleted)
	if status := <-joined; status != statusSuccess {
		t.Fatalf("the join: %d", status)
	}
	if err := <-left; err != nil || len(b.listed()) != 0 {
		t.Errorf("%v, networks %v", err, b.listed())
	}
}

// TestDisconnectAfterClose: a closed driver says that it did nothing.
func TestDisconnectAfterClose(t *testing.T) {
	t.Parallel()
	d, _, _ := joinedDriver(t)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := leave(t.Context(), t, d); err == nil {
		t.Error("nil after Close")
	}
}
