// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bluez_test

import (
	"errors"
	"runtime"
	"testing"

	"thingfabric.dev/go-fabric/ble/bluez"
)

// TestExportedOnEveryPlatform is a caller that names the package's
// adapter and sentinels without a build tag: it compiles on every GOOS
// (review #158). Off Linux the constructors are ErrUnsupported.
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
	if _, err := bluez.NewCentral(t.Context(), bluez.DefaultAdapter); !errors.Is(err, bluez.ErrUnsupported) {
		t.Fatalf("NewCentral off Linux = %v, want ErrUnsupported", err)
	}
	if _, err := bluez.NewPeripheralWithOptions(t.Context(), bluez.PeripheralOptions{Adapter: bluez.DefaultAdapter}); !errors.Is(err, bluez.ErrUnsupported) {
		t.Fatalf("NewPeripheralWithOptions off Linux = %v, want ErrUnsupported", err)
	}
}
