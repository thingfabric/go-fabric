// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/mdns"
)

// stopTestSalt is a 16-byte SPAKE2+ salt (spake2.PBKDFMinSaltSize).
var stopTestSalt = []byte("SPAKE2P Key Salt")

// TestWindowAPIsAfterStop (review II, R2-P2-stop-02): once the node has
// stopped, the host's window calls return ErrStopped, an administrator's
// window is refused, and nothing arms a timer on the node's clock.
func TestWindowAPIsAfterStop(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	n, fake, _ := commissionedKeeperNode(t, nil)
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.OpenOwnWindow(ctx, 0); !errors.Is(err, ErrStopped) {
		t.Errorf("OpenOwnWindow after Stop = %v, want ErrStopped", err)
	}
	creds := WindowCredentials{Discriminator: 0x123, Passcode: 20202020, PBKDFIterations: 1000, Salt: stopTestSalt}
	if err := n.OpenBasicWindow(ctx, creds); !errors.Is(err, ErrStopped) {
		t.Errorf("OpenBasicWindow after Stop = %v, want ErrStopped", err)
	}
	if err := n.CloseWindow(ctx); !errors.Is(err, ErrStopped) {
		t.Errorf("CloseWindow after Stop = %v, want ErrStopped", err)
	}
	// An administrator's OpenCommissioningWindow dispatched after the
	// bridge stopped: the window refuses it, with a verifier or without.
	for _, params := range []core.OpenWindowParams{{CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic}, enhanced(testVerifier(t))} {
		if err := n.br.CommissioningWindow().OpenWindow(ctx, params); !errors.Is(err, bridge.ErrStopped) {
			t.Errorf("an administrator's window (basic %v) after Stop = %v, want bridge.ErrStopped", params.Kind == core.WindowKindBasic, err)
		}
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("armed after the calls: %v", armed)
	}
	if w := n.Window(); w.Open {
		t.Errorf("window open after Stop: %+v", w)
	}
}

// publishRecorder records the commissionable publishes it receives.
type publishRecorder struct {
	*mdns.Noop
	mu        sync.Mutex
	published []error // each commissionable publish's ctx.Err()
}

func (a *publishRecorder) Publish(ctx context.Context, svc mdns.Service) error {
	if svc.ServiceType == mdns.ServiceTypeCommissionable {
		a.mu.Lock()
		a.published = append(a.published, ctx.Err())
		a.mu.Unlock()
	}
	return a.Noop.Publish(ctx, svc)
}

func (a *publishRecorder) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.published)
}

// TestTransitionDuringStopAnnouncesNothing (review II, R2-P2-stop-04): a
// window transition between the start of Stop and the bridge's stop — the
// own window's timer, an administrator's command, here the window opened
// directly — publishes no commissionable record and reaches no BLE step:
// Stop withdraws every record itself. Before, the transition announced
// under the cancelled window lifetime.
func TestTransitionDuringStopAnnouncesNothing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	adv := &publishRecorder{Noop: mdns.NewNoop()}
	n, _, _ := commissionedKeeperNode(t, adv)
	// Stop's first step (stopParts): the window lifetime ends and the
	// keepers' gate closes.
	n.cancelWindow()
	n.keeperMu.Lock()
	n.stopping = true
	n.stopFlag.Store(true)
	n.keeperMu.Unlock()
	before := adv.count()
	if err := n.br.CommissioningWindow().OpenOwnWindow(ctx, 0); err != nil {
		t.Fatalf("the window's open in the gap: %v", err)
	}
	if got := adv.count() - before; got != 0 {
		t.Errorf("%d commissionable publishes after Stop began (ctx errors %v), want none", got, adv.published[before:])
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}
