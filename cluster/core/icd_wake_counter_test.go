// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"log/slog"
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
	"thingfabric.dev/go-fabric/internal/versiontest"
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
// out before the store has the counter or covers it. Where a restart would not
// skip the steps, the wake takes none: they are taken once the store has the
// counter again.
func TestICDWakeStepsTheCounterBeforeTheMessage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refusal error
		past    uint32 // how far the counter is past what the store holds
		stepped bool   // the wake took the steps
		sent    bool
	}{
		"the store takes the counter":                            {nil, 0, true, true},
		"the store refuses it, a restart skips it":               {errors.New("refused"), 0, true, true},
		"the store refuses it, a restart skips all but the last": {errors.New("refused"), icd.BootBump - 1, false, false},
		"the store refuses it, a restart repeats it":             {errors.New("refused"), icd.BootBump, false, false},
		"the store takes the counter again":                      {nil, icd.BootBump, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				st := &gatedCounterStore{Store: icdStore(t), refusal: tc.refusal}
				rec := &icdRecorder{}
				s := newICDServer(t, core.ICDManagementConfig{
					Version:          versiontest.Profile(),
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
					st.gate, st.refusal = refused, errors.New("refused")
					s.Counter().Advance(tc.past)
					st.refusal = tc.refusal
				}
				st.gate = gate
				before, version := s.Counter().Value(), s.MatterDataVersion()

				steps := uint32(0)
				if tc.stepped {
					steps = 2
				}
				heard := uint32(0)
				s.OnModeEvent(func(_ context.Context, e core.ICDModeEvent) {
					if e == core.ICDActiveModeEntered {
						heard = s.Counter().Value()
					}
				})
				s.NoteActivity() // the message that wakes the device
				if heard != before+steps {
					t.Errorf("the host heard of the active mode at the counter %d, want %d", heard, before+steps)
				}
				read, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), icddef.AttrIcdCounter)
				if read != before+steps {
					t.Errorf("ICDCounter %v as the message is served, want %d", read, before+steps)
				}
				if moved := s.MatterDataVersion() != version; moved != tc.stepped {
					t.Errorf("the DataVersion moved: %t, the counter: %t", moved, tc.stepped)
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
				if v := s.Counter().Value(); !tc.stepped && !tc.sent && v != before {
					t.Errorf("the counter went on to %d from %d without the store", v, before)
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
		s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), Store: icdStore(t), Clock: clocktest.New(icdEpoch)})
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
				_ = s.Stop(t.Context())
			}
		})
		s.NoteActivity()
		synctest.Wait()
		if n := rec.count(); n != 0 {
			t.Errorf("%d Check-Ins of a stopped server", n)
		}
	})
}

// TestICDCounterStaysWhereARestartResumes: with a store that refuses every
// write, no number of wakes takes the counter past the value a restart begins
// with, so a client that registers then holds a start value no later Check-In
// is behind, and no value goes out twice.
func TestICDCounterStaysWhereARestartResumes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		open := make(chan struct{})
		close(open)
		st := &gatedCounterStore{Store: icdStore(t)}
		rec := &icdRecorder{}
		cfg := core.ICDManagementConfig{
			Version:          versiontest.Profile(),
			IdleModeDuration: 4, MaximumCheckInBackoff: 4, ActiveModeDuration: 2000, ActiveModeThreshold: 1000,
			ClientsSupportedPerFabric: 2, Store: st, Clock: clocktest.New(icdEpoch), Logger: slog.New(slog.DiscardHandler),
		}
		s := newICDServer(t, cfg)
		s.SetCheckInSender(rec.send)
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		for _, node := range []datatype.NodeID{0x10, 0x11} {
			if _, err := s.MatterInvoke(icdInvokeCtx(1, privAdminister), icddef.CmdRegisterClient, icddef.RegisterClientRequest{
				CheckInNodeId: node, MonitoredSubject: uint64(node), Key: icdKey(1), ClientType: icddef.ClientTypePermanent,
			}); err != nil {
				t.Fatal(err)
			}
		}
		st.gate, st.refusal = open, errors.New("refused")
		for range 2 * icd.BootBump {
			s.EnterIdleMode()
			s.NoteActivity()
			synctest.Wait()
		}
		served := s.Counter().Value()
		_ = s.Stop(t.Context())
		st.gate, st.refusal = nil, nil
		again := newICDServer(t, cfg)
		if err := again.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		defer func() { _ = again.Stop(context.Background()) }()
		if from := again.Counter().Value(); from < served {
			t.Errorf("a restart begins at %d, behind the served %d", from, served)
		}
		seen := map[uint32]bool{}
		for _, req := range rec.sent {
			if seen[req.Counter] {
				t.Fatalf("the counter %d went out twice", req.Counter)
			}
			seen[req.Counter] = true
		}
	})
}
