// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	hostpanic "thingfabric.dev/go-fabric/internal/observe"
)

// panickingDem is a manager every hook of which panics while broken is set.
type panickingDem struct {
	keptHost
	broken atomic.Bool
}

func (h *panickingDem) call() {
	if h.broken.Load() {
		panic("the appliance's driver is broken")
	}
}

func (h *panickingDem) PowerAdjust(context.Context, int64, uint32, dem.AdjustmentCauseEnum) error {
	h.call()
	return nil
}
func (h *panickingDem) PowerAdjustCompleted(context.Context) error { h.call(); return nil }
func (h *panickingDem) Pause(context.Context, uint32, dem.AdjustmentCauseEnum) error {
	h.call()
	return nil
}
func (h *panickingDem) PauseCompleted(context.Context) error { h.call(); return nil }
func (h *panickingDem) PowerRangeAdjust(context.Context, *int64, *int64, uint32, dem.AdjustmentCauseEnum) error {
	h.call()
	return nil
}
func (h *panickingDem) PowerRangeAdjustCompleted(context.Context) error { h.call(); return nil }
func (h *panickingDem) ApproxEnergyDuringSession(context.Context) int64 { h.call(); return 7 }

// TestAnApplianceThatPanicsIsInNoSession: the panic of a manager when a session begins
// reaches the caller with no session left: the appliance is asked to end it, as it may
// have begun, and the next request begins one. One that panics at the session's end has
// it ended all the same, and an end whose energy it did not say is not told. What a store
// keeps says so.
func TestAnApplianceThatPanicsIsInNoSession(t *testing.T) {
	t.Parallel()
	for name, tc := range demSessionCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := &panickingDem{}
				h.broken.Store(true)
				srv, ev := keptDEM(t, tc.features, h)
				serveDEM(t, srv, ev)
				request := func() error { return nil }
				switch name {
				case "pause":
					if err := srv.SetForecast(t.Context(), triggerForecast(demEpoch(time.Now()))); err != nil {
						t.Fatal(err)
					}
					request = func() error {
						return demInvoke(srv, dem.CmdPauseRequest, dem.PauseRequestRequest{Duration: 20, Cause: dem.AdjustmentCauseGridOptimization})
					}
				case "power adjustment":
					if err := srv.SetPowerAdjustmentCapability(t.Context(), triggerCapability()); err != nil {
						t.Fatal(err)
					}
					request = func() error {
						return demInvoke(srv, dem.CmdPowerAdjustRequest, dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: dem.AdjustmentCauseGridOptimization})
					}
				case "power range":
					request = func() error {
						return demInvoke(srv, dem.CmdPowerRangeAdjustRequest, rangeRequest(new(int64(2000)), nil))
					}
				}
				kept := srv.MatterKeptStates()[0]
				none := kept.Value()
				h.take()
				if hostpanic.Catch(func() { _ = request() }) == nil {
					t.Error("the manager's panic does not reach the caller")
				}
				fault := strings.Replace(tc.cancel, fmt.Sprint(dem.CauseOffline), fmt.Sprint(dem.CauseFault), 1)
				wantCalls(t, "after the panic", h, fault)
				ev.take()
				if srv.EsaState() != dem.ESAStateOnline || kept.Value() != none {
					t.Errorf("ESAState %d, kept %s after the panic, want Online and no session", srv.EsaState(), kept.Value())
				}
				h.broken.Store(false)
				if err := request(); err != nil {
					t.Fatalf("the next request: %v", err)
				}
				if srv.EsaState() != tc.state {
					t.Errorf("ESAState %d, want %d", srv.EsaState(), tc.state)
				}
				if ids := ev.ids(); len(ids) != 1 {
					t.Errorf("events %v, want the session's begin", ids)
				}
				h.broken.Store(true)
				if name != "pause" { // a request for the running session ends that one
					if hostpanic.Catch(func() { _ = request() }) == nil || srv.EsaState() != dem.ESAStateOnline || kept.Value() != none {
						t.Errorf("ESAState %d, kept %s after the panic in a running session, want Online and no session", srv.EsaState(), kept.Value())
					}
					h.broken.Store(false)
					if err := request(); err != nil {
						t.Fatalf("the request after it: %v", err)
					}
					h.broken.Store(true)
				}
				ev.take()
				time.Sleep(time.Minute)
				synctest.Wait()
				if srv.EsaState() != dem.ESAStateOnline || kept.Value() != none {
					t.Errorf("ESAState %d, kept %s after the session's time, want Online and no session", srv.EsaState(), kept.Value())
				}
				for _, e := range ev.take() {
					if _, resumed := e.data.(dem.ResumedEvent); !resumed {
						t.Errorf("told %#v, whose energy nobody said", e.data)
					}
				}
			})
		})
	}
}
