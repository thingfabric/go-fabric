// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
)

// TestEraseBesideACompletingCommission: a commission that succeeds on the
// device while Erase deletes its node says where the device is and leaves no
// protocol peer behind; the address then makes a node to use it.
func TestEraseBesideACompletingCommission(t *testing.T) {
	t.Parallel()
	for name, at := range map[string]func(s commissioner.Step) bool{
		"the flow's last step": func(s commissioner.Step) bool { return s.Number == 98 && s.Phase != commissioner.StepStarted },
		"the node's start": func(s commissioner.Step) bool {
			return s.Name == commissioner.StepSubscribe && s.Phase == commissioner.StepStarted
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := quietSite(t)
			pair := site.UncommissionedPair(fabrictest.PairOptions{})
			reg := pair.Controller.Registry()
			erased := false
			o := client.CommissionOptions{OnAttestationFailure: unjudged}
			o.Progress = func(_ context.Context, s commissioner.Step) {
				if !erased && at(s) {
					erased = true
					reg.Erase(context.Background())
				}
			}
			_, err := pair.Controller.CommissionNode(parityCtx(t), pair.Device, o)
			var gone *client.NodeGoneError
			if !erased || !errors.As(err, &gone) || !errors.Is(err, client.ErrClosed) {
				t.Fatalf("erased %v, Commission = %v", erased, err)
			}
			if reg.Size() != 0 || fabrictestseam.ControllerOf(pair.Controller).Peers().Get(gone.Address) != nil {
				t.Fatalf("%d nodes, or the peer of %v stays", reg.Size(), gone.Address)
			}
			n, err := reg.ForAddress(parityCtx(t), gone.Address, "")
			if err != nil || !n.IsCommissioned() {
				t.Fatalf("ForAddress = %v, %v", n, err)
			}
		})
	}
}
