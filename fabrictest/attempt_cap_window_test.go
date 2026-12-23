// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"testing"

	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// TestWindowBackAfterTheAttemptCapStaysLockedOut: twenty wrong passcodes
// close a node's basic window. The node without a fabric brings its own
// window back at once, and that window admits no further attempt while the
// lockout runs; one the host opens does.
func TestWindowBackAfterTheAttemptCapStaysLockedOut(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	ctx := testContext(t)
	u := site.UncommissionedPair(fabrictest.PairOptions{})
	if err := u.Device.OpenWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	wrong := fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) { o.Passcode++ }}
	for range 20 {
		if _, err := u.Controller.Commission(ctx, u.Device, wrong); err == nil {
			t.Fatal("commissioned with a wrong passcode")
		}
	}
	if w := u.Device.Node().Window(); w.Kind != node.WindowOwn {
		t.Fatalf("window %+v, want the node's own window back", w)
	}
	if _, err := u.Controller.PASE(ctx, u.Device); err == nil {
		t.Fatal("PASE established during the lockout")
	}
	if err := u.Device.OpenWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Controller.PASE(ctx, u.Device); err != nil {
		t.Errorf("PASE in the window the host opened: %v", err)
	}
}
