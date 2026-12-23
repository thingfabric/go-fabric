// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/client/discovery"
)

// idleTransport is a transport whose search ends at once.
type idleTransport struct {
	discovery.Transport
	kind discovery.TransportKind
	err  error
}

func (t idleTransport) Kind() discovery.TransportKind { return t.kind }

func (t idleTransport) FindContinuously(context.Context, DiscoveryIdentifier, func(discovery.Device)) error {
	return t.err
}

// TestPairRaceReportsInTransportOrder: once a device won, the search of each
// transport is reported — the winner's succeeded, the other's skipped — in
// the order the transports were configured, each once, and PASE after them; a
// search that failed before is not reported again.
func TestPairRaceReportsInTransportOrder(t *testing.T) {
	t.Parallel()
	phases := map[PairingPhase]string{PairingStarted: "started", PairingSucceeded: "succeeded", PairingSkipped: "skipped", PairingFailed: "failed"}
	for name, tc := range map[string]struct {
		winner discovery.TransportKind
		bleErr error
		want   []string
	}{
		"IP won": {winner: discovery.TransportIP, want: []string{
			PairingStepDiscoveryIP + " succeeded", PairingStepDiscoveryBLE + " skipped", "PASE succeeded",
		}},
		"BLE won": {winner: discovery.TransportBLE, want: []string{
			PairingStepDiscoveryIP + " skipped", PairingStepDiscoveryBLE + " succeeded", "PASE succeeded",
		}},
		"the BLE search failed": {winner: discovery.TransportIP, bleErr: errors.New("no adapter"), want: []string{
			PairingStepDiscoveryIP + " succeeded", "PASE succeeded",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for range 50 {
				var got []string
				r := &pairRace{ctx: t.Context(), multi: true, progress: func(_ context.Context, st PairingStep) {
					got = append(got, st.Name+" "+phases[st.Phase])
				}}
				ip := r.observe(idleTransport{kind: discovery.TransportIP})
				ble := r.observe(idleTransport{kind: discovery.TransportBLE, err: tc.bleErr})
				// The searches start in either order.
				_ = ble.FindContinuously(t.Context(), DiscoveryIdentifier{}, nil)
				_ = ip.FindContinuously(t.Context(), DiscoveryIdentifier{}, nil)
				got = nil
				r.won(tc.winner, nil)
				if !slices.Equal(got, tc.want) {
					t.Fatalf("reports %q, want %q", got, tc.want)
				}
			}
		})
	}
}
