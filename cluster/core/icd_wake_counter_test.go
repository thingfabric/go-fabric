// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/store/memstore"
)

// gatedCounterStore holds each write of the ICDCounter until gate is closed,
// once gate is set, and then refuses it with refusal.
type gatedCounterStore struct {
	*memstore.Store
	gate    chan struct{}
	refusal error
}

func (s *gatedCounterStore) SaveICDCounter(ctx context.Context, v uint32) error {
	if s.gate != nil {
		<-s.gate
		if s.refusal != nil {
			return s.refusal
		}
	}
	return s.Store.SaveICDCounter(ctx, v)
}

// TestICDWakeStepsTheCounterBeforeTheMessage: the message that wakes an idle
// device is served after the ICDCounter took the steps of the wake's
// Check-Ins (TC-ICDB-2.3 step 6 reads it so), and the wake waits for neither
// the store nor a send. Each Check-In carries one of the steps, and none goes
// out before the store has the counter or covers it.
func TestICDWakeStepsTheCounterBeforeTheMessage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refusal error
		past    uint32 // how far the counter is past what the store covers
		sent    bool
	}{
		"the store takes the counter":                {nil, 0, true},
		"the store refuses it, a restart skips it":   {errors.New("refused"), 0, true},
		"the store refuses it, a restart repeats it": {errors.New("refused"), icd.BootBump, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				st := &gatedCounterStore{Store: icdStore(t), refusal: tc.refusal}
				rec := &icdRecorder{}
				s := newICDServer(t, core.ICDManagementConfig{
					IdleModeDuration: 4, MaximumCheckInBackoff: 4, ActiveModeDuration: 2000, ActiveModeThreshold: 1000,
					ClientsSupportedPerFabric: 2, Store: st, Clock: inflight.WithGroup(clocktest.New(icdEpoch), inflight.New("icd-wake")),
				})
				s.SetCheckInSender(rec.send)
				if err := s.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				synctest.Wait() // the start's own pass
				for _, node := range []datatype.NodeID{0x10, 0x11} {
					if _, err := s.MatterInvoke(icdInvokeCtx(1, privAdminister), icddef.CmdRegisterClient, icddef.RegisterClientRequest{
						CheckInNodeId: node, MonitoredSubject: uint64(node), Key: icdKey(1), ClientType: icddef.ClientTypePermanent,
					}); err != nil {
						t.Fatal(err)
					}
				}
				s.EnterIdleMode()
				gate := make(chan struct{})
				if tc.past > 0 {
					refused := make(chan struct{})
					close(refused)
					st.gate = refused
					s.Counter().Advance(tc.past)
				}
				st.gate = gate
				before, version := s.Counter().Value(), s.MatterDataVersion()

				heard := uint32(0)
				s.OnModeEvent(func(_ context.Context, e core.ICDModeEvent) {
					if e == core.ICDActiveModeEntered {
						heard = s.Counter().Value()
					}
				})
				s.NoteActivity() // the message that wakes the device
				if heard != before+2 {
					t.Errorf("the host heard of the active mode at the counter %d, want %d", heard, before+2)
				}
				read, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), icddef.AttrIcdCounter)
				if read != before+2 {
					t.Errorf("ICDCounter %v as the message is served, want %d: a step for each client", read, before+2)
				}
				if s.MatterDataVersion() == version {
					t.Error("the DataVersion stayed")
				}
				synctest.Wait()
				if n := rec.count(); n != 0 {
					t.Errorf("%d Check-Ins before the store answered", n)
				}
				close(gate)
				synctest.Wait()
				got := make([]uint32, 0, len(rec.sent))
				for _, req := range rec.sent {
					got = append(got, req.Counter)
				}
				want := []uint32{before + 1, before + 2}
				if !tc.sent {
					want = nil
				}
				if !slices.Equal(got, want) {
					t.Errorf("Check-Ins with %v, want %v", got, want)
				}
			})
		})
	}
}

// TestICDStopFromTheWakesObserver: a host that stops the server as it hears of
// the active mode is not kept waiting for Check-Ins that have not begun, and
// none goes out.
func TestICDStopFromTheWakesObserver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rec := &icdRecorder{}
		s := newICDServer(t, core.ICDManagementConfig{Store: icdStore(t), Clock: clocktest.New(icdEpoch)})
		s.SetCheckInSender(rec.send)
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if _, err := s.MatterInvoke(icdInvokeCtx(1, privAdminister), icddef.CmdRegisterClient, icddef.RegisterClientRequest{
			CheckInNodeId: 0x10, MonitoredSubject: 0x10, Key: icdKey(1), ClientType: icddef.ClientTypePermanent,
		}); err != nil {
			t.Fatal(err)
		}
		s.EnterIdleMode()
		s.OnModeEvent(func(_ context.Context, e core.ICDModeEvent) {
			if e == core.ICDActiveModeEntered {
				s.Stop()
			}
		})
		s.NoteActivity()
		synctest.Wait()
		if n := rec.count(); n != 0 {
			t.Errorf("%d Check-Ins of a stopped server", n)
		}
	})
}
