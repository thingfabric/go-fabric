// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// cancelAt is a Progress hook that notes the reports in steps and cancels at
// step 20.1's phase.
func cancelAt(phase commissioner.StepPhase, cancel func(), steps *[]string) func(context.Context, commissioner.Step) {
	return func(_ context.Context, s commissioner.Step) {
		*steps = append(*steps, fmt.Sprintf("%d.%d %s", s.Number, s.Sub, s.Phase))
		if s.Name == commissioner.StepComplete && s.Phase == phase {
			cancel()
		}
	}
}

// TestCompleteCommissioningCutOff: the completion of a split commissioning
// reports the cut-off as a commissioning does. A cancel before it deletes the
// node with the device untold, one from it on changes nothing.
func TestCompleteCommissioningCutOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		phase commissioner.StepPhase
		want  []string
	}{
		{"canceled before", commissioner.StepStarted, []string{"20.1 started", "20.1 failed"}},
		{"canceled at it", commissioner.StepUncancelable, []string{"20.1 started", "20.1 uncancelable", "20.1 succeeded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			site := quietSite(t)
			u := site.UncommissionedPair(fabrictest.PairOptions{})
			h := initiate(t, site, u, 0x4242)
			reg := u.Controller.Registry()
			before := reg.Size()
			var steps []string
			var n *client.Node
			err := site.Run(parityCtx(t), func(ctx context.Context) (err error) {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				n, err = reg.CompleteCommissioning(ctx, h.addr.NodeID, client.CompleteOptions{
					DiscoveryData: h.dd, SessionParameters: h.params, Progress: cancelAt(tc.phase, cancel, &steps),
				})
				return err
			})
			if !slices.Equal(steps, tc.want) {
				t.Errorf("reports %q, want %q", steps, tc.want)
			}
			armed := u.Device.Node().Root().GeneralCommissioning.FailSafeArmed()
			if tc.phase == commissioner.StepStarted {
				if !errors.Is(err, context.Canceled) || n != nil || reg.Size() != before || !armed {
					t.Fatalf("%v, node %v, fail-safe armed %v; want the cancel, no node and a device that was not told", err, n, armed)
				}
				return
			}
			if err != nil || armed || n.Record().CommissionedAt.IsZero() || n.CommissioningUnfinished() {
				t.Fatalf("%v, fail-safe armed %v; want a commissioned node", err, armed)
			}
		})
	}
}

// TestResumeCommissioningCutOff: a resume canceled before the cut-off leaves
// the commissioning unfinished, one canceled from it on finishes it and starts
// the node.
func TestResumeCommissioningCutOff(t *testing.T) {
	t.Parallel()
	site := quietSite(t)
	u := site.UncommissionedPair(fabrictest.PairOptions{})
	reg := u.Controller.Registry()
	n := unfinishedNode(t, site, u)
	resume := func(phase commissioner.StepPhase) (steps []string, err error) {
		err = site.Run(parityCtx(t), func(ctx context.Context) error {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			return reg.ResumeCommissioning(ctx, n, client.ResumeOptions{Progress: cancelAt(phase, cancel, &steps)})
		})
		return steps, err
	}
	steps, err := resume(commissioner.StepStarted)
	if want := []string{"20.1 started", "20.1 failed"}; !errors.Is(err, context.Canceled) || !n.CommissioningUnfinished() || !slices.Equal(steps, want) {
		t.Fatalf("canceled before: %v, unfinished %v, reports %q, want the cancel, true and %q", err, n.CommissioningUnfinished(), steps, want)
	}
	steps, err = resume(commissioner.StepUncancelable)
	if want := []string{"20.1 started", "20.1 uncancelable", "20.1 succeeded", "21.1 started", "21.1 succeeded"}; err != nil || n.CommissioningUnfinished() || !slices.Equal(steps, want) {
		t.Fatalf("canceled at it: %v, unfinished %v, reports %q, want nil, false and %q", err, n.CommissioningUnfinished(), steps, want)
	}
	if err := site.Eventually(parityCtx(t), "the default subscription", n.SubscriptionActive); err != nil {
		t.Fatal(err)
	}
}

// unfinishedNode is a node of u whose device holds the fabric and whose answer
// was lost.
func unfinishedNode(t *testing.T, site *fabrictest.Site, u *fabrictest.Pair) *client.Node {
	t.Helper()
	h := initiate(t, site, u, 0x4242)
	deviceOff := offline(u)
	u.Device.Node().Root().GeneralCommissioning.OnCommissioningComplete(func(context.Context, datatype.FabricIndex) { site.Net().Filter(deviceOff) })
	var n *client.Node
	err := site.Run(parityCtx(t), func(ctx context.Context) (err error) {
		n, err = u.Controller.Registry().CompleteCommissioning(ctx, h.addr.NodeID, client.CompleteOptions{DiscoveryData: h.dd, SessionParameters: h.params})
		return err
	})
	site.Net().Filter(nil)
	if n == nil || !n.CommissioningUnfinished() {
		t.Fatalf("CompleteCommissioning = %v, want an unfinished node", err)
	}
	return n
}

// offline drops what u's device sends.
func offline(u *fabrictest.Pair) func(fabrictest.Datagram) bool {
	from := u.Device.Addr()
	return func(d fabrictest.Datagram) bool { return !d.From.IP.Equal(from.IP) || d.From.Port != from.Port }
}

// TestCommissionedStartHeldByAHook: a hook of the host's that does not return
// holds the node's start for commissionedStartWait and no longer. The
// commissioning stands, the node is not started, and Start brings it up once the
// hook returned.
func TestCommissionedStartHeldByAHook(t *testing.T) {
	t.Parallel()
	site := quietSite(t)
	u := site.UncommissionedPair(fabrictest.PairOptions{})
	reg := u.Controller.Registry()
	n := unfinishedNode(t, site, u)
	const bound = 5 * time.Minute
	release := make(chan struct{})
	var began, ended time.Time
	err := site.Run(parityCtx(t), func(ctx context.Context) error {
		err := reg.ResumeCommissioning(ctx, n, client.ResumeOptions{Progress: func(_ context.Context, s commissioner.Step) {
			if s.Name == commissioner.StepSubscribe && s.Phase == commissioner.StepStarted {
				began = site.Fake().Now()
				client.HoldJobs(n, release)
			}
		}})
		ended = site.Fake().Now()
		return err
	})
	if took := ended.Sub(began); !errors.Is(err, client.ErrStartOverdue) || errors.Is(err, context.DeadlineExceeded) || took < bound || took > bound+time.Second {
		t.Errorf("after %v: %v, want ErrStartOverdue after %v", took, err, bound)
	}
	if n.CommissioningUnfinished() || n.Record().CommissionedAt.IsZero() || client.IsStarted(n) {
		t.Errorf("unfinished %v, started %v; want a commissioned node that is not started", n.CommissioningUnfinished(), client.IsStarted(n))
	}
	close(release)
	if err := site.Run(parityCtx(t), n.Start); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(parityCtx(t), "the default subscription", n.SubscriptionActive); err != nil {
		t.Fatal(err)
	}
}

// TestCompleteOnASessionLostAtTheCutOff: a session lost while the host hears
// that a cancel comes too late is not replaced. The command does not go out, so
// a resume leaves the commissioning open with the error as it is, and a
// completion, whose device was not told either, keeps no node.
func TestCompleteOnASessionLostAtTheCutOff(t *testing.T) {
	t.Parallel()
	lose := func(u *fabrictest.Pair, steps *[]string) func(context.Context, commissioner.Step) {
		return func(ctx context.Context, s commissioner.Step) {
			*steps = append(*steps, fmt.Sprintf("%d.%d %s", s.Number, s.Sub, s.Phase))
			if s.Phase == commissioner.StepUncancelable {
				for _, n := range u.Controller.Registry().Nodes() {
					client.LoseSessions(ctx, n)
				}
			}
		}
	}
	want := []string{"20.1 started", "20.1 uncancelable", "20.1 failed"}
	var unconfirmed *commissioner.UnconfirmedError
	t.Run("completion", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{})
		h := initiate(t, site, u, 0x4242)
		reg := u.Controller.Registry()
		before := reg.Size()
		var steps []string
		err := site.Run(parityCtx(t), func(ctx context.Context) error {
			_, err := reg.CompleteCommissioning(ctx, h.addr.NodeID, client.CompleteOptions{DiscoveryData: h.dd, SessionParameters: h.params, Progress: lose(u, &steps)})
			return err
		})
		if !errors.Is(err, peer.ErrNoSession) || errors.As(err, &unconfirmed) || reg.Size() != before || !slices.Equal(steps, want) {
			t.Fatalf("%v, %d nodes, reports %q; want ErrNoSession, %d and %q", err, reg.Size(), steps, before, want)
		}
		if !u.Device.Node().Root().GeneralCommissioning.FailSafeArmed() {
			t.Fatal("the device was told")
		}
	})
	t.Run("resume", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{})
		n := unfinishedNode(t, site, u)
		var steps []string
		err := site.Run(parityCtx(t), func(ctx context.Context) error {
			return u.Controller.Registry().ResumeCommissioning(ctx, n, client.ResumeOptions{Progress: lose(u, &steps)})
		})
		if !errors.Is(err, peer.ErrNoSession) || !n.CommissioningUnfinished() || !slices.Equal(steps, want) {
			t.Fatalf("%v, unfinished %v, reports %q; want ErrNoSession, true and %q", err, n.CommissioningUnfinished(), steps, want)
		}
	})
}

// TestCommissionWithFinalizeHasNoCutOffReport: a commission whose
// FinalizeCommissioning ends the commissioning sends no CommissioningComplete
// and reports no cut-off. A cancel before the hand-off ends it; one from its end
// on changes nothing.
func TestCommissionWithFinalizeHasNoCutOffReport(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late %v", late), func(t *testing.T) {
			t.Parallel()
			site := quietSite(t)
			u := site.UncommissionedPair(fabrictest.PairOptions{})
			reg := u.Controller.Registry()
			var n *client.Node
			handedOver, reported := false, false
			err := site.Run(parityCtx(t), func(ctx context.Context) (err error) {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				d := client.Device{Addresses: []discovery.Address{{IP: u.Device.Addr().AddrPort().Addr(), Port: u.Device.Addr().AddrPort().Port()}}}
				if n, err = reg.ForDevice(ctx, d, ""); err != nil {
					return err
				}
				return reg.Commission(ctx, n, client.CommissionOptions{Options: commissioner.Options{
					Passcode: u.Device.Passcode(), Addresses: []*net.UDPAddr{u.Device.Addr()}, OnAttestationFailure: unjudged,
					Progress: func(_ context.Context, s commissioner.Step) {
						reported = reported || s.Phase == commissioner.StepUncancelable
						if !late && s.Name == "AccessControl" {
							cancel()
						}
					},
					FinalizeCommissioning: func(context.Context, exchange.PeerAddress, *discovery.Device, *sessionparams.Parameters) error {
						handedOver = true
						cancel()
						return nil
					},
				}})
			})
			if reported || handedOver != late || late != (err == nil) || n.IsCommissioned() != late {
				t.Fatalf("%v, reported %v, handed over %v, commissioned %v", err, reported, handedOver, n.IsCommissioned())
			}
			if late && !n.SubscriptionActive() {
				if err := site.Eventually(parityCtx(t), "the default subscription", n.SubscriptionActive); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
