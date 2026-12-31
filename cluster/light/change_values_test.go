// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAListenerMayCommandTheServer: a listener told a command's colour, a
// step's or a host set's sends the server a command and returns. No lock a
// command takes is held while it runs.
func TestAListenerMayCommandTheServer(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(0, 0))
	srv, err := light.New(light.Config{Version: versiontest.Profile(), Features: ccdef.FeatureXy, ManageTransitions: true, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	stops := 0
	defer srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
		if _, ok := c.Value(ccdef.AttrCurrentX); !ok {
			return
		}
		stops++
		if _, err := srv.MatterInvoke(ctx, ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{}); err != nil {
			t.Error(err)
		}
	})()
	for _, tenths := range []uint16{0, 20} {
		req := ccdef.MoveToColorRequest{ColorX: 10000 + 1000*tenths, ColorY: 10000, TransitionTime: tenths}
		if _, err := srv.MatterInvoke(t.Context(), ccdef.CmdMoveToColor, req); err != nil {
			t.Fatal(err)
		}
	}
	for range 30 {
		clk.Advance(100 * time.Millisecond)
	}
	if err := srv.SetAttributes(t.Context(), specbase.Values{ccdef.AttrCurrentX: uint16(5)}); err != nil {
		t.Fatal(err)
	}
	if stops != 3 {
		t.Errorf("%d changes of the colour, want the command's, the one step the listener stopped the movement at, and the host's", stops)
	}
}

// TestASetInsideAWriterIsTold: the colour a device reports from inside its
// writer is told once the command let go of the server, and before it returns.
func TestASetInsideAWriterIsTold(t *testing.T) {
	t.Parallel()
	srv, err := light.New(light.Config{Version: versiontest.Profile(), Features: ccdef.FeatureXy})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetColorWriter(writerFunc(func(ctx context.Context, c ccdef.Color) error {
		c.X = 7
		srv.Set(ctx, c)
		return nil
	}))
	var told []any
	defer srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
		v, _ := c.Value(ccdef.AttrCurrentX)
		told = append(told, v)
		if _, err := srv.MatterInvoke(ctx, ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{}); err != nil {
			t.Error(err)
		}
	})()
	if _, err := srv.MatterInvoke(t.Context(), ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 10000, ColorY: 10000}); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 || told[0] != uint16(7) {
		t.Errorf("CurrentX told as %v, want the device's 7", told)
	}
}

type writerFunc func(ctx context.Context, c ccdef.Color) error

func (f writerFunc) SetColor(ctx context.Context, c ccdef.Color) error { return f(ctx, c) }

// TestCloseLeavesNoTimer: MatterClose drops the reports the quieters hold back
// with their timers, also while a listener keeps the server's queue, and what
// waits in the queue arms none that outlives the listener.
func TestCloseLeavesNoTimer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Unix(1000, 0))
		srv, err := light.New(light.Config{Version: versiontest.Profile(), Features: ccdef.FeatureXy, ManageTransitions: true, Clock: clk})
		if err != nil {
			t.Fatal(err)
		}
		set := func(x uint16) {
			if err := srv.SetAttributes(context.Background(), specbase.Values{ccdef.AttrCurrentX: x}); err != nil {
				t.Error(err)
			}
		}
		set(10) // reported at once
		set(20) // held back
		if n := clk.Pending(); n != 1 {
			t.Fatalf("%d timers before the close, want one", n)
		}
		reached, free := make(chan struct{}), make(chan struct{})
		var once sync.Once
		srv.OnAttributeChange(func(context.Context, contract.Change) {
			once.Do(func() {
				close(reached)
				<-free
			})
		})
		go set(30)
		<-reached
		if err := srv.MatterClose(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := clk.Pending(); n != 0 {
			t.Errorf("%d timers armed after MatterClose, want none", n)
		}
		close(free)
		synctest.Wait()
		if n := clk.Pending(); n != 0 {
			t.Errorf("%d timers armed once the listener returned, want none", n)
		}
	})
}
