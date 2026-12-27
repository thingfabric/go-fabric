// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// dialCentral is a BLE central whose Connect is connect.
type dialCentral struct {
	*bletest.Central
	connect func(ctx context.Context) error
}

func (c dialCentral) Connect(ctx context.Context, _ ble.Peripheral) (ble.Connection, error) {
	return nil, c.connect(ctx)
}

// TestPairBLEDialFailureClass: a BLE candidate whose channel does not open
// fails as a device not reached, as one whose PASE got no answer does.
//
// In matter.js opening the channel is part of the attempt
// (ControllerCommissioner.ts:464-471 at 2fc8945be). A connection that fails,
// a radio that refuses it included, is tried three times, as ble.Dial does, and
// is a BleError then (NobleBleChannel.ts:152-160, NobleBleChannel.ts:294), without a BLE interface the
// attempt ends with PairRetransmissionLimitReachedError at once; either way
// commission rejects with PeerCommunicationError
// (ControllerCommissioner.ts:424-432). An abort is an AbortedError
// (NobleBleChannel.ts:148-151, :246-255) and keeps the caller's reason.
func TestPairBLEDialFailureClass(t *testing.T) {
	t.Parallel()
	pair := func(t *testing.T, connect func(ctx context.Context, cancel context.CancelFunc) error, edit func(*controller.PairOptions)) (*diagreport.Report, error) {
		t.Helper()
		site, dev, c := siteController(t, fabrictest.Topology{BLE: true, Configure: func(cfg *node.Config) {
			cfg.Network.WiFi = &node.WiFi{Driver: &wifiDriver{}}
		}}, nil)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		var err error
		_ = site.Run(ctx, func(rctx context.Context) error {
			pctx, pcancel := context.WithCancel(rctx)
			defer pcancel()
			opts := controller.PairOptions{
				BLE:                  dialCentral{bletest.NewCentral(dev.BLE()), func(ctx context.Context) error { return connect(ctx, pcancel) }},
				WiFi:                 &commissioner.WiFiNetwork{SSID: "lab", Credentials: "secret12"},
				OnAttestationFailure: attestation.Policy{On: attestation.Accept},
				SearchTimeout:        20 * time.Second,
			}
			if edit != nil {
				edit(&opts)
			}
			_, err = c.Pair(pctx, controller.ByCode(manualCode(t, dev)), controller.WithoutIPSearch(opts))
			return nil
		})
		id, ok := diagreport.ReportID(err)
		r, found := c.DiagnosticReport(id)
		if !ok || !found {
			t.Fatalf("Pair: %v, without a report", err)
		}
		return r, err
	}
	unreached := func(err error) bool {
		var pe *commissioner.PeerCommunicationError
		var pr *commissioner.PairRetransmissionLimitReachedError
		return errors.As(err, &pe) && errors.As(err, &pr)
	}

	t.Run("the radio refuses the connection", func(t *testing.T) {
		t.Parallel()
		refused := errors.New("bletest: adapter off")
		var attempts atomic.Int32
		r, err := pair(t, func(context.Context, context.CancelFunc) error { attempts.Add(1); return refused }, nil)
		if !unreached(err) || !errors.Is(err, refused) {
			t.Fatalf("Pair: %v, want a PeerCommunicationError around the radio's error", err)
		}
		if n := attempts.Load(); n != 3 {
			t.Errorf("%d connections tried, want 3", n)
		}
		cands := r.Pairing.Discovery.Candidates
		if len(cands) == 0 || cands[0].Error == nil || !slices.Contains(cands[0].Error.Kinds, diagreport.KindPASEUnreachable) {
			t.Fatalf("candidates %+v, want %s", cands, diagreport.KindPASEUnreachable)
		}
	})
	t.Run("the caller cancels while it connects", func(t *testing.T) {
		t.Parallel()
		_, err := pair(t, func(ctx context.Context, cancel context.CancelFunc) error {
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}, nil)
		if !errors.Is(err, context.Canceled) || unreached(err) {
			t.Fatalf("Pair: %v, want the cancel as it is", err)
		}
	})
}
