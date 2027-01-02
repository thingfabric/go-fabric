// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/commissionbound"
)

// uncancelable counts the reports PairingUncancelable in l.
func (l *progressLog) uncancelable() (n int) {
	for _, s := range l.lines() {
		if strings.HasSuffix(s, " uncancelable") {
			n++
		}
	}
	return n
}

// TestPairCancelAroundTheCutOff: a cancel of Pair's ctx before the report
// PairingUncancelable ends the pairing and leaves the device without our
// fabric. From the report on it changes nothing: the node is commissioned,
// started and subscribed, and Pair returns no error.
func TestPairCancelAroundTheCutOff(t *testing.T) {
	t.Parallel()
	at := func(name string, phase controller.PairingPhase) func(controller.PairingStep) bool {
		return func(s controller.PairingStep) bool { return s.Name == name && s.Phase == phase }
	}
	for _, tc := range []struct {
		name   string
		cancel func(controller.PairingStep) bool
		late   bool
	}{
		{"before it", at(commissioner.StepComplete, controller.PairingStarted), false},
		{"in it", at(commissioner.StepComplete, controller.PairingUncancelable), true},
		{"at the fabric label", at("OperationalCredentials.UpdateFabricLabel", controller.PairingStarted), true},
		{"at the node's start", at(commissioner.StepSubscribe, controller.PairingStarted), true},
	} {
		for _, byAddress := range []bool{false, true} {
			name := tc.name + ", found"
			if byAddress {
				name = tc.name + ", by address"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				p := newCutPairing(t)
				c := p.open()
				t.Cleanup(func() { _ = p.run(c.Close) })
				l := &progressLog{}
				var n *client.Node
				err := p.run(func(ctx context.Context) (err error) {
					ctx, cancel := context.WithCancel(ctx)
					defer cancel()
					o := controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}, Progress: func(ctx context.Context, s controller.PairingStep) {
						l.add(ctx, s)
						if tc.cancel(s) {
							cancel()
						}
					}}
					if byAddress {
						o.Address = p.dev.Addr()
					}
					n, err = c.Pair(ctx, controller.ByCode(manualCode(t, p.dev)), o)
					return err
				})
				if !tc.late {
					if !errors.Is(err, context.Canceled) || l.uncancelable() != 0 || p.fabrics() != 0 || len(c.UnfinishedCommissionings()) != 0 {
						t.Fatalf("Pair = %v, %d reports, %d fabrics on the device; want the cancel, none and none", err, l.uncancelable(), p.fabrics())
					}
					return
				}
				if err != nil || l.uncancelable() != 1 {
					t.Fatalf("Pair = %v, progress %q; want no error and one uncancelable", err, l.lines())
				}
				p.ordinary(n)
			})
		}
	}
}

// TestPairUncancelableReportedOnce: CommissioningComplete that is lost on the
// way is retransmitted, and the report is not made again.
func TestPairUncancelableReportedOnce(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	l := &progressLog{}
	var lost, told atomic.Int32
	p.dev.Node().Root().GeneralCommissioning.OnCommissioningComplete(func(context.Context, datatype.FabricIndex) { told.Add(1) })
	to := p.dev.Addr()
	err := p.pair(c, controller.PairOptions{Progress: func(ctx context.Context, s controller.PairingStep) {
		l.add(ctx, s)
		if s.Phase == controller.PairingUncancelable {
			p.site.Net().Filter(func(d fabrictest.Datagram) bool {
				return !d.To.IP.Equal(to.IP) || d.To.Port != to.Port || lost.Add(1) > 2
			})
		}
	}})
	p.site.Net().Filter(nil)
	if err != nil || lost.Load() <= 2 || told.Load() != 1 || l.uncancelable() != 1 {
		t.Fatalf("Pair = %v, %d datagrams to the device, told %d times, %d reports; want it told once after two losses, and one report", err, lost.Load(), told.Load(), l.uncancelable())
	}
}

// TestPairUncancelableHookMayCallTheController: the hook holds no lock of the
// controller, for its own calls and for another goroutine's while it waits.
func TestPairUncancelableHookMayCallTheController(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	ask := func() error {
		nodes := c.Nodes()
		if len(nodes) != 1 || !nodes[0].CommissioningUnfinished() || len(c.UnfinishedCommissionings()) != 0 {
			return errors.New("the node is not noted before its device is told, or already listed for the host to settle")
		}
		n := nodes[0]
		_, _, _ = n.Record(), n.ConnectionState(), c.Inventory()
		if err := c.Registry().Decommission(context.Background(), n); !errors.Is(err, client.ErrFabricOperationInProgress) {
			return errors.Join(errors.New("another operation of the node ran"), err)
		}
		return nil
	}
	var errs []error
	err := p.pair(c, controller.PairOptions{Progress: func(_ context.Context, s controller.PairingStep) {
		if s.Phase == controller.PairingUncancelable {
			other := make(chan error)
			go func() { other <- ask() }()
			errs = append(errs, <-other, ask())
		}
	}})
	if err := errors.Join(append(errs, err)...); err != nil || len(errs) != 2 {
		t.Fatalf("%d calls, %v", len(errs), err)
	}
}

// TestPairFailedEarlierIsNotUncancelable: a commissioning that fails before its
// last step does not report PairingUncancelable.
func TestPairFailedEarlierIsNotUncancelable(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	l := &progressLog{}
	err := p.run(func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(manualCode(t, p.dev)), controller.PairOptions{Progress: l.add})
		return err
	})
	if err == nil || l.uncancelable() != 0 || !slices.Contains(l.lines(), "10.1 OperationalCredentials.DeviceAttestation failed") {
		t.Fatalf("Pair = %v, progress %q", err, l.lines())
	}
}

// TestPairDeviceGoneAfterItsCommissioning: a device that disappears as soon as
// it confirmed its commissioning fails the node's start within its bound, and
// the commissioning stands. The node subscribes by itself once the device is
// back.
func TestPairDeviceGoneAfterItsCommissioning(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	t.Cleanup(func() { _ = p.run(c.Close) })
	l := &progressLog{}
	addr := p.dev.Addr().String()
	var start, end time.Time
	var n *client.Node
	err := p.run(func(ctx context.Context) (err error) {
		n, err = c.Pair(ctx, controller.ByCode(manualCode(t, p.dev)), controller.PairOptions{
			OnAttestationFailure: attestation.Policy{On: attestation.Accept},
			Progress: func(ctx context.Context, s controller.PairingStep) {
				l.add(ctx, s)
				switch {
				case s.Name == commissioner.StepComplete && s.Phase == controller.PairingSucceeded:
					p.site.Net().Filter(func(d fabrictest.Datagram) bool { return d.From.String() != addr && d.To.String() != addr })
				case s.Name == commissioner.StepSubscribe && s.Phase == controller.PairingStarted:
					start = p.site.Fake().Now()
				case s.Name == commissioner.StepSubscribe:
					end = p.site.Fake().Now()
				}
			},
		})
		return err
	})
	if got := l.lines(); err == nil || got[len(got)-1] != "21.1 Subscribe failed" || end.Sub(start) > commissionbound.UncancelableWait {
		t.Fatalf("Pair = %v, the start took %v, progress %q", err, end.Sub(start), got)
	}
	if n == nil || n.CommissioningUnfinished() || n.Record().CommissionedAt.IsZero() || n.SubscriptionActive() {
		t.Fatalf("node %v, want it commissioned and not subscribed", n)
	}
	p.site.Net().Filter(nil)
	p.ordinary(n)
}
