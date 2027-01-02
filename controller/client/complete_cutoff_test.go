// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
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
	h := initiate(t, site, u, 0x4242)
	reg := u.Controller.Registry()
	u.Device.Node().Root().GeneralCommissioning.OnCommissioningComplete(func(context.Context, datatype.FabricIndex) {
		from := u.Device.Addr()
		site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.From.IP.Equal(from.IP) || d.From.Port != from.Port })
	})
	var n *client.Node
	err := site.Run(parityCtx(t), func(ctx context.Context) (err error) {
		n, err = reg.CompleteCommissioning(ctx, h.addr.NodeID, client.CompleteOptions{DiscoveryData: h.dd, SessionParameters: h.params})
		return err
	})
	site.Net().Filter(nil)
	if n == nil || !n.CommissioningUnfinished() {
		t.Fatalf("CompleteCommissioning = %v, want an unfinished node", err)
	}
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
