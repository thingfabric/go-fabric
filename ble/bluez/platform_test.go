// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bluez_test

import (
	"errors"
	"io"
	"runtime"
	"testing"

	"thingfabric.dev/go-fabric/ble/bluez"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/ble"
)

// The radios are concrete types on every platform, each a radio and a
// Closer without an assertion.
var (
	_ ble.Central             = (*bluez.Central)(nil)
	_ io.Closer               = (*bluez.Central)(nil)
	_ contract.GATTPeripheral = (*bluez.Peripheral)(nil)
	_ io.Closer               = (*bluez.Peripheral)(nil)
)

// TestExportedOnEveryPlatform is a caller that names the package's
// adapter, sentinels and radios without a build tag: it compiles on every
// GOOS. Off Linux the constructors are ErrUnsupported.
func TestExportedOnEveryPlatform(t *testing.T) {
	if bluez.DefaultAdapter != "hci0" {
		t.Fatalf("DefaultAdapter %q", bluez.DefaultAdapter)
	}
	sentinels := []error{bluez.ErrUnsupported, bluez.ErrNoAdapter, bluez.ErrServing, bluez.ErrNoMatterService}
	for i, a := range sentinels {
		for j, b := range sentinels {
			if (i == j) != errors.Is(a, b) {
				t.Fatalf("errors.Is(%v, %v) = %v", a, b, i != j)
			}
		}
	}
	if runtime.GOOS == "linux" {
		return
	}
	if _, err := bluez.NewCentral(t.Context(), bluez.Options{}); !errors.Is(err, bluez.ErrUnsupported) {
		t.Fatalf("NewCentral off Linux = %v, want ErrUnsupported", err)
	}
	if _, err := bluez.NewPeripheral(t.Context(), bluez.Options{Adapter: bluez.DefaultAdapter}); !errors.Is(err, bluez.ErrUnsupported) {
		t.Fatalf("NewPeripheral off Linux = %v, want ErrUnsupported", err)
	}
}

// TestCloseNilSafe: Close on a nil or zero radio returns nil on every
// GOOS, so a deferred Close after a failed constructor is safe, and RadioErr
// says that there is none.
func TestCloseNilSafe(t *testing.T) {
	var c *bluez.Central
	var p *bluez.Peripheral
	for name, cl := range map[string]io.Closer{
		"nil Central":     c,
		"zero Central":    &bluez.Central{},
		"nil Peripheral":  p,
		"zero Peripheral": &bluez.Peripheral{},
	} {
		if err := cl.Close(); err != nil {
			t.Fatalf("%s: Close = %v, want nil", name, err)
		}
		if err := cl.(interface{ RadioErr() error }).RadioErr(); err == nil {
			t.Fatalf("%s: RadioErr = nil, and there is no radio", name)
		}
	}
}
