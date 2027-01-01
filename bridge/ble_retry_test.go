// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// flakyGATT is a radio that refuses as often as it is told to: registrations,
// advertisements, or a service that the platform withdraws while it is served.
type flakyGATT struct {
	*bletest.Radio
	refuseService, refuseAdvertise int
	registered, advertised         int
	withdraw                       chan struct{}
}

var errRadioAway = errors.New("bletest: the radio is away")

func (g *flakyGATT) RegisterService(ctx context.Context, c3 []byte) (contract.GATTService, error) {
	g.registered++
	if g.refuseService > 0 {
		g.refuseService--
		return nil, errRadioAway
	}
	svc, err := g.Radio.RegisterService(ctx, c3)
	return flakyService{svc, g.withdraw}, err
}

func (g *flakyGATT) Advertise(ctx context.Context, adv contract.BLEAdvertisement) error {
	g.advertised++
	if g.refuseAdvertise > 0 {
		g.refuseAdvertise--
		return errRadioAway
	}
	return g.Radio.Advertise(ctx, adv)
}

type flakyService struct {
	contract.GATTService
	withdraw chan struct{}
}

func (s flakyService) Serve(ctx context.Context, accept func(contract.BLEConnection)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		select {
		case <-s.withdraw:
			cancel(errRadioAway)
		case <-ctx.Done():
		}
	}()
	if err := s.GATTService.Serve(ctx, accept); err != nil {
		return err
	}
	if cause := context.Cause(ctx); errors.Is(cause, errRadioAway) {
		return cause
	}
	return nil
}

func newFlakyBLE(t *testing.T) (*tcpHarness, *flakyGATT, *clocktest.Fake) {
	t.Helper()
	p := &bletest.Peripheral{Address: "C0:FF:EE:00:00:06", Discriminator: 3840, VendorID: 0xFFF1, ProductID: 0x8001}
	g := &flakyGATT{Radio: p.Radio(), withdraw: make(chan struct{})}
	clk := clocktest.New(time.Unix(1_800_000_000, 0))
	return newConnHarness(t, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", GATT: g, Clock: clk}), g, clk
}

func advertises(g *flakyGATT) func() bool {
	return func() bool { _, on := g.Advertising(); return on }
}

// TestARefusedAdvertisementIsTriedAgain: a radio that refuses a step of the
// schedule is asked again, and the schedule goes on where it was.
func TestARefusedAdvertisementIsTriedAgain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		h, g, clk := newFlakyBLE(t)
		if err := h.bridge.StartBLE(t.Context(), bleWindow); err != nil {
			t.Fatal(err)
		}
		waitArmed(t, clk, bleEarlySleep)
		g.refuseAdvertise = 3
		clk.Advance(bleEarlySleep)
		for _, pause := range []time.Duration{bleRetryFirst, 2 * bleRetryFirst, 4 * bleRetryFirst} {
			waitArmed(t, clk, pause)
			clk.Advance(pause)
		}
		waitArmed(t, clk, bleLateSleep-7*bleRetryFirst)
		if g.advertised != 5 {
			t.Errorf("%d advertisements asked for, want 5", g.advertised)
		}
		if ads, stops := g.Advertisements(); len(ads) != 2 || ads[1].Interval != bleLateInterval || stops != 0 {
			t.Fatalf("advertisements %v, %d stops; want the late step running", ads, stops)
		}
	})
}

// TestARadioThatIsNotThereYetIsTriedAgain: a StartBLE whose service the platform
// refuses answers so, and the bridge goes on trying until the service and the
// advertisement are there.
func TestARadioThatIsNotThereYetIsTriedAgain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		h, g, clk := newFlakyBLE(t)
		g.refuseService = 3
		if err := h.bridge.StartBLE(t.Context(), bleWindow); !errors.Is(err, errRadioAway) {
			t.Fatalf("StartBLE = %v, want the refusal", err)
		}
		for _, pause := range []time.Duration{bleRetryFirst, 2 * bleRetryFirst, 4 * bleRetryFirst} {
			waitArmed(t, clk, pause)
			clk.Advance(pause)
		}
		settle(t, "the service served", func() bool { on, _ := g.Serving(); return on })
		settle(t, "advertised", advertises(g))
	})
}

// TestAWithdrawnServiceIsRegisteredAgain: a service the platform withdraws while
// the window is open takes the advertisement with it, and both come back.
func TestAWithdrawnServiceIsRegisteredAgain(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		h, g, clk := newFlakyBLE(t)
		if err := h.bridge.StartBLE(t.Context(), bleWindow); err != nil {
			t.Fatal(err)
		}
		settle(t, "advertised", advertises(g))
		g.withdraw <- struct{}{}
		settle(t, "the advertisement stopped", func() bool { _, on := g.Advertising(); return !on })
		waitArmed(t, clk, bleRetryFirst)
		clk.Advance(bleRetryFirst)
		settle(t, "the service served again", func() bool { on, _ := g.Serving(); return on })
		settle(t, "advertised again", advertises(g))
	})
}

// TestTheEndOfTheWindowEndsTheRetry: WithdrawBLE, StopBLE and Stop leave no
// attempt behind, and neither does a StartBLE whose own caller gave up.
func TestTheEndOfTheWindowEndsTheRetry(t *testing.T) {
	t.Parallel()
	ends := map[string]func(*Bridge, context.Context) error{
		"withdraw": (*Bridge).WithdrawBLE,
		"stop BLE": (*Bridge).StopBLE,
		"stop":     (*Bridge).Stop,
	}
	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				h, g, clk := newFlakyBLE(t)
				g.refuseService = 100
				_ = h.bridge.StartBLE(t.Context(), bleWindow)
				waitArmed(t, clk, bleRetryFirst)
				if err := end(h.bridge, t.Context()); err != nil {
					t.Fatal(err)
				}
				clk.Advance(time.Hour)
				settle(t, "nothing tried", func() bool { return g.registered == 1 })
			})
		})
	}
	t.Run("the caller gave up", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			h, g, clk := newFlakyBLE(t)
			g.refuseService = 100
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := h.bridge.StartBLE(ctx, bleWindow); err == nil {
				t.Fatal("StartBLE succeeded")
			}
			clk.Advance(time.Hour)
			settle(t, "nothing tried", func() bool { return g.registered == 1 })
		})
	})
}
