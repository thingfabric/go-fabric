// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/contract"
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

// TestAnApplianceThatPanicsIsInNoSession: a manager that panics when a session begins is
// one that refuses it: FAILURE, no session, and the next request begins one. One that
// panics at the session's end has it ended all the same. What a store keeps says so.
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
				demWantStatus(t, "the panic", request(), contract.StatusFailure)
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
				h.broken.Store(true)
				time.Sleep(time.Minute)
				synctest.Wait()
				if srv.EsaState() != dem.ESAStateOnline || kept.Value() != none {
					t.Errorf("ESAState %d, kept %s after the session's time, want Online and no session", srv.EsaState(), kept.Value())
				}
			})
		})
	}
}
