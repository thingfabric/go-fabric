// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// A server without a gate runs every request; one with a gate passes the gate's error on.
func TestDeviceGateAsk(t *testing.T) {
	away := errors.New("away")
	for name, tc := range map[string]struct {
		gate contract.DeviceGate
		want error
	}{
		"no gate":  {},
		"lets run": {gate: func(context.Context) error { return nil }},
		"refuses":  {gate: func(context.Context) error { return away }, want: away},
	} {
		if err := tc.gate.Ask(t.Context()); !errors.Is(err, tc.want) {
			t.Errorf("%s: Ask = %v, want %v", name, err, tc.want)
		}
	}
}
