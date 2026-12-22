// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/datatype"
)

// TestReportsForgetDeletedNode (review II, R2-P6-bound-2209): a node that
// leaves the registry leaves the reports' operational-id map too; a
// decommission alone keeps it, since Deleted follows and names the node
// by it. Before, the map kept every node ever seen.
func TestReportsForgetDeletedNode(t *testing.T) {
	t.Parallel()
	f := newPSFixture()
	f.svc.ctrl = &controller.Controller{}
	r := &f.svc.reports
	r.svc = f.svc
	r.known = map[string]datatype.NodeID{"n": datatype.NodeID(psCamera)}
	r.decommissioned("n")
	r.mu.Lock()
	_, kept := r.known["n"]
	r.mu.Unlock()
	if !kept {
		t.Fatal("the decommission forgot the node's id before Deleted")
	}
	r.deleted("n")
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.known) != 0 {
		t.Errorf("known after Deleted = %v, want empty", r.known)
	}
}

// TestNewInEveryOrder (E16, review #83): the service observes the
// controller's registry itself, so it gets its cameras' reports whichever
// way New and the nodes' start are ordered — built after the nodes
// started, before a node is paired, and on a ManualStart controller
// before Registry().Start — and a New over a controller whose Close has
// begun fails with ErrControllerClosed. Before, the service got no report
// unless its Reports had been installed on the configuration before
// controller.New, and a wrong order passed the check.
func TestNewInEveryOrder(t *testing.T) {
	t.Parallel()
	firstReport := func(d *devSite) {
		d.t.Helper()
		d.eventually("the service's first report", func() bool { return len(d.reports()) > 0 })
	}
	t.Run("after the nodes started", func(t *testing.T) {
		t.Parallel()
		d := newDevSite(t)
		d.startService()
		firstReport(d)
	})
	t.Run("before the pairing", func(t *testing.T) {
		t.Parallel()
		d := newDevSiteWith(t, false, func(d *devSite) { d.startService() })
		firstReport(d)
	})
	t.Run("on a ManualStart controller before Registry().Start", func(t *testing.T) {
		t.Parallel()
		d := newDevSiteWith(t, true, func(d *devSite) {
			d.startService()
			d.run(d.c.Registry().Start)
		})
		firstReport(d)
	})
	t.Run("after the controller's Close", func(t *testing.T) {
		t.Parallel()
		d := newDevSite(t)
		d.run(d.c.Close)
		svc, err := New(context.Background(), d.c, Config{})
		if !errors.Is(err, ErrControllerClosed) {
			if svc != nil {
				d.run(svc.Close)
			}
			t.Fatalf("New over a closed controller = %v, want ErrControllerClosed", err)
		}
	})
}
