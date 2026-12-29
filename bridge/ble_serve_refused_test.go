// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// refusingRadio is a radio whose platform registers the GATT service and
// then withdraws it: the service's Serve fails at once.
type refusingRadio struct{ *bletest.Radio }

func (refusingRadio) RegisterService(context.Context, []byte) (contract.GATTService, error) {
	return refusedService{}, nil
}

type refusedService struct{}

func (refusedService) Serve(context.Context, func(contract.BLEConnection)) error {
	return errors.New("bletest: service withdrawn")
}

// TestStartBLEServiceRefusedStopsAdvertising: a GATT service the platform
// withdraws ends the advertisement StartBLE began, so the node does not
// announce itself as commissionable over BLE with no service behind it.
func TestStartBLEServiceRefusedStopsAdvertising(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		p := &bletest.Peripheral{Address: "C0:FF:EE:00:00:05"}
		h := newConnHarness(t, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", GATT: refusingRadio{p.Radio()}})
		if err := h.bridge.StartBLE(t.Context(), bleWindow); err != nil {
			t.Fatalf("StartBLE: %v", err)
		}
		h.bridge.ble.mu.Lock()
		advDone := h.bridge.ble.advDone
		h.bridge.ble.mu.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := waitBLE(ctx, advDone); err != nil {
			t.Fatalf("the advertisement still runs after the service was refused: %v", err)
		}
		if _, advertising := p.Radio().Advertising(); advertising {
			t.Fatal("advertising after the service was refused")
		}
	})
}
