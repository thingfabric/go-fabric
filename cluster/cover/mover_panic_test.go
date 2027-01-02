// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cover_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/cover"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// panickingMover is a Mover whose driver panics.
type panickingMover struct{}

func (panickingMover) GoTo(context.Context, *uint16, *uint16) error { panic("the driver is broken") }

func (panickingMover) Stop(context.Context) error { panic("the driver is broken") }

// TestAMoverThatPanicsRestoresTheTarget: as one that refuses does.
func TestAMoverThatPanicsRestoresTheTarget(t *testing.T) {
	t.Parallel()
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), InitialPositionPercent100ths: 6000, Mover: panickingMover{}})
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the Mover's panic does not reach the caller")
			}
		}()
		_, _ = srv.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), wcdef.CmdUpOrOpen, nil)
	}()
	if got := readU16(t, srv, wcdef.AttrTargetPositionLiftPercent100ths); got != 6000 {
		t.Errorf("target %d after the panic, want the former 6000", got)
	}
}
