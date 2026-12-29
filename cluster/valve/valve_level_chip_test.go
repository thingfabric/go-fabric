// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package valve_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// The Level and TimeSync rules, by meaning a port of connectedhomeip
// src/app/clusters/valve-configuration-and-control-server/tests/TestValveConfigurationAndControlCluster.cpp
// at 043d5633. The server is ahead of matter.js, whose
// ValveConfigurationAndControlServer.ts:14 is the empty subclass
// (notes/parity/by_design.md BD-chip-Valve-RulesInServer).

// levelHost is a valve with a level and a default open level.
type levelHost struct {
	*fakeHost
	current, target           uint8
	currentKnown, targetKnown bool
	defaultLevel              uint8
	levelSets                 []uint8
}

var (
	_ valvedef.LevelSource            = (*levelHost)(nil)
	_ valvedef.DefaultOpenLevelSource = (*levelHost)(nil)
)

func (h *levelHost) CurrentLevel(context.Context) (uint8, bool) { return h.current, h.currentKnown }
func (h *levelHost) TargetLevel(context.Context) (uint8, bool)  { return h.target, h.targetKnown }
func (h *levelHost) DefaultOpenLevel(context.Context) uint8     { return h.defaultLevel }
func (h *levelHost) SetDefaultOpenLevel(_ context.Context, p uint8) error {
	h.levelSets = append(h.levelSets, p)
	h.defaultLevel = p
	return nil
}

func newLevelHost() *levelHost {
	return &levelHost{fakeHost: fullyObservedHost(), current: 0, currentKnown: true, defaultLevel: 100}
}

func status(err error) contract.Status {
	if err == nil {
		return contract.StatusSuccess
	}
	if sce, ok := errors.AsType[im.StatusCodeError](err); ok {
		return sce.MatterStatusCode()
	}
	return contract.StatusFailure
}

// TestValveSelectionRefusalNamesTheInterface: a declared LVL or
// DefaultOpenLevel the source or the configuration cannot carry is
// ErrSelection naming what is missing. TS is not refused without a time:
// the node hands its time as the server joins the topology
// (TestValveTimeSyncTakesTheNodesTime).
func TestValveSelectionRefusalNamesTheInterface(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		cfg  valve.Config
		want string
	}{
		{valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost(), Features: valvedef.FeatureLevel}, "LevelSource"},
		{valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost(), Attributes: []datatype.AttributeID{valvedef.AttrDefaultOpenLevel}, Features: valvedef.FeatureLevel}, "LevelSource"},
		{valve.Config{Version: versiontest.Profile(), Source: newLevelHost(), Features: valvedef.FeatureLevel, Attributes: []datatype.AttributeID{valvedef.AttrLevelStep}, LevelStep: 51}, "LevelStep"},
		{valve.Config{Version: versiontest.Profile(), Source: newLevelHost(), Features: 1 << 2}, "undefined"},
		{valve.Config{Version: versiontest.Profile(), Source: newLevelHost(), Attributes: []datatype.AttributeID{valvedef.AttrLevelStep}}, "valve:"},
	} {
		if _, err := valve.New(c.cfg); !errors.Is(err, valve.ErrSelection) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want ErrSelection naming %s", c.cfg, err, c.want)
		}
	}
}

// TestValveLevelServerMatchesTheGeneratedDefinition holds the featured
// selections against matter.js's element (spectest.CheckServer), as
// chip's AttributeTestLevelStep, AttributeTestDefaultOpenLevel,
// AttributeTestTimeSync and AttributeTestAll list them.
func TestValveLevelServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	for _, cfg := range []valve.Config{
		{Version: versiontest.Profile(), Source: newLevelHost(), Features: valvedef.FeatureLevel},
		{Version: versiontest.Profile(), Source: newLevelHost(), Features: valvedef.FeatureTimeSync},
		{
			Version: versiontest.Profile(),
			Source:  newLevelHost(), Features: valvedef.FeatureLevel | valvedef.FeatureTimeSync,
			Attributes: []datatype.AttributeID{valvedef.AttrDefaultOpenLevel, valvedef.AttrLevelStep}, LevelStep: 10,
		},
	} {
		srv := mustServer(valve.New(cfg))
		spectest.CheckServer(t, srv, valvedef.Definition(versiontest.Profile()), uint32(cfg.Features))
		if srv.FeatureMap() != uint32(cfg.Features) {
			t.Errorf("FeatureMap = 0x%X, want 0x%X", srv.FeatureMap(), cfg.Features)
		}
	}
}

// TestValveReadLevelChip ports ReadAttributeTestLevel and
// ReadAttributeTestDefaultOpenLevel: the levels are the source's, null
// while unknown; DefaultOpenLevel and LevelStep are served where declared.
func TestValveReadLevelChip(t *testing.T) {
	t.Parallel()
	h := newLevelHost()
	h.current, h.targetKnown = 40, false
	srv := mustServer(valve.New(valve.Config{
		Version: versiontest.Profile(),
		Source:  h, Features: valvedef.FeatureLevel,
		Attributes: []datatype.AttributeID{valvedef.AttrDefaultOpenLevel, valvedef.AttrLevelStep}, LevelStep: 20,
	}))
	for id, want := range map[datatype.AttributeID]any{
		valvedef.AttrCurrentLevel: uint8(40), valvedef.AttrTargetLevel: nil,
		valvedef.AttrDefaultOpenLevel: uint8(100), valvedef.AttrLevelStep: uint8(20),
	} {
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != want {
			t.Errorf("attribute 0x%X = %v, %v; want %v", id, v, ok, want)
		}
	}
	if got := srv.MatterDescribe().Reportable; !slices.Contains(got, valvedef.AttrCurrentLevel) || !slices.Contains(got, valvedef.AttrTargetLevel) {
		t.Errorf("description Reportable = %v, want the levels", got)
	}
	plain := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))
	if _, ok := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrCurrentLevel); ok {
		t.Error("CurrentLevel answered without the Level feature")
	}
}

// TestValveWriteDefaultOpenLevelChip ports
// WriteAttributeTestDefaultOpenLevelOutOfRange and the LevelStep check of
// the write (ValveConfigurationAndControlCluster.cpp:175-192).
func TestValveWriteDefaultOpenLevelChip(t *testing.T) {
	t.Parallel()
	h := newLevelHost()
	srv := mustServer(valve.New(valve.Config{
		Version: versiontest.Profile(),
		Source:  h, Features: valvedef.FeatureLevel,
		Attributes: []datatype.AttributeID{valvedef.AttrDefaultOpenLevel, valvedef.AttrLevelStep}, LevelStep: 20,
	}))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, c := range []struct {
		value uint64
		want  contract.Status
	}{{0, contract.StatusConstraintError}, {101, contract.StatusConstraintError}, {30, contract.StatusConstraintError}, {40, contract.StatusSuccess}, {100, contract.StatusSuccess}} {
		if got := status(func() error { _, err := srv.MatterWrite(ctx, valvedef.AttrDefaultOpenLevel, c.value); return err }()); got != c.want {
			t.Errorf("DefaultOpenLevel %d = %v, want %v", c.value, got, c.want)
		}
	}
	if !slices.Equal(h.levelSets, []uint8{40, 100}) {
		t.Errorf("SetDefaultOpenLevel calls = %v, want [40 100]", h.levelSets)
	}
	// Unchanged: a no-op success, no call (chip
	// ValveConfigurationAndControlCluster.cpp:182).
	if _, err := srv.MatterWrite(ctx, valvedef.AttrDefaultOpenLevel, uint64(100)); err != nil || len(h.levelSets) != 2 {
		t.Errorf("unchanged write: %v, calls %v", err, h.levelSets)
	}
}

// TestValveOpenLevelChip ports OpenCommandFieldsValidation and the Level
// rules of HandleOpenCommand
// (ValveConfigurationAndControlCluster.cpp:312-341): an absent TargetLevel
// opens to DefaultOpenLevel where served, else 100; a TargetLevel off the
// LevelStep grid is CONSTRAINT_ERROR. Without LVL a TargetLevel is
// refused, where chip ignores it (BD-chip-Valve-RulesInServer).
func TestValveOpenLevelChip(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	open := func(srv *valve.Server, req valvedef.OpenRequest) error {
		_, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, req)
		return err
	}
	lvl := func(v uint8) *uint8 { return &v }

	bare := newLevelHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: bare, Features: valvedef.FeatureLevel}))
	if err := open(srv, valvedef.OpenRequest{}); err != nil || *bare.openCalls[0].TargetLevel != 100 {
		t.Errorf("Open without TargetLevel or DefaultOpenLevel: %v, %+v; want level 100", err, bare.openCalls)
	}

	h := newLevelHost()
	h.defaultLevel = 60
	stepped := mustServer(valve.New(valve.Config{
		Version: versiontest.Profile(),
		Source:  h, Features: valvedef.FeatureLevel,
		Attributes: []datatype.AttributeID{valvedef.AttrDefaultOpenLevel, valvedef.AttrLevelStep}, LevelStep: 20,
	}))
	if err := open(stepped, valvedef.OpenRequest{}); err != nil || *h.openCalls[0].TargetLevel != 60 {
		t.Errorf("Open without TargetLevel: %v, %+v; want DefaultOpenLevel 60", err, h.openCalls)
	}
	if got := status(open(stepped, valvedef.OpenRequest{TargetLevel: lvl(30)})); got != contract.StatusConstraintError || len(h.openCalls) != 1 {
		t.Errorf("TargetLevel 30 off a 20 step = %v, calls %d; want CONSTRAINT_ERROR and no call", got, len(h.openCalls))
	}
	for _, l := range []uint8{40, 100} {
		if err := open(stepped, valvedef.OpenRequest{TargetLevel: lvl(l)}); err != nil {
			t.Errorf("TargetLevel %d: %v", l, err)
		}
	}
	// The wire payload's TargetLevel: a percent, "min 1"
	// (valve-configuration-and-control.element.ts:62).
	if _, err := invokeWire(ctx, stepped, valvedef.CmdOpen, map[uint8]any{1: uint64(0)}); status(err) != contract.StatusConstraintError {
		t.Errorf("tag-map TargetLevel 0 = %v, want CONSTRAINT_ERROR", err)
	}
	if _, err := invokeWire(ctx, stepped, valvedef.CmdOpen, map[uint8]any{1: uint64(80)}); err != nil || *h.openCalls[len(h.openCalls)-1].TargetLevel != 80 {
		t.Errorf("tag-map TargetLevel 80: %v", err)
	}

	plain := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))
	if got := status(open(plain, valvedef.OpenRequest{TargetLevel: lvl(50)})); got != contract.StatusConstraintError {
		t.Errorf("TargetLevel without LVL = %v, want CONSTRAINT_ERROR", got)
	}
}

// TestValveAutoCloseTimeChip ports SetAutoCloseTimeNoIntegerOverflow and the
// TimeSync rules of OpenValve/CloseValve
// (ValveConfigurationAndControlCluster.cpp:243-247, :350-354, :391-413): an
// Open sets AutoCloseTime to the Matter time plus the opening's duration (the
// request's, else DefaultOpenDuration) in epoch-us, without overflow; a null
// duration or an unsynchronized time leaves it null; a Close clears it.
func TestValveAutoCloseTimeChip(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	const now = uint32(1700000000 - 946684800)
	synced := true
	h := fullyObservedHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: h, Features: valvedef.FeatureTimeSync}))
	srv.AttachMatterTime(func() (uint32, bool) { return now, synced })
	read := func() any {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrAutoCloseTime)
		return v
	}
	if v := read(); v != nil {
		t.Errorf("AutoCloseTime before an Open = %v, want null", v)
	}
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Value: 5000}}); err != nil {
		t.Fatal(err)
	}
	if want := (uint64(now) + 5000) * 1_000_000; read() != want {
		t.Errorf("AutoCloseTime = %v, want %d (no uint32 overflow)", read(), want)
	}
	// The valve closed by itself: RemainingDuration null → null.
	h.remainingKnown = false
	if v := read(); v != nil {
		t.Errorf("AutoCloseTime after the self-close = %v, want null", v)
	}
	h.remainingKnown = true
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{}); err != nil {
		t.Fatal(err)
	}
	if want := (uint64(now) + 300) * 1_000_000; read() != want {
		t.Errorf("AutoCloseTime from DefaultOpenDuration = %v, want %d", read(), want)
	}
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdClose, nil); err != nil || read() != nil {
		t.Errorf("AutoCloseTime after Close = %v (%v), want null", read(), err)
	}
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Null: true}}); err != nil || read() != nil {
		t.Errorf("AutoCloseTime for an indefinite opening = %v (%v), want null", read(), err)
	}
	synced = false
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Value: 60}}); err != nil || read() != nil {
		t.Errorf("AutoCloseTime without a synchronized time = %v (%v), want null", read(), err)
	}
	h.openErr = errors.New("jammed")
	synced = true
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Value: 60}}); err == nil || read() != nil {
		t.Errorf("a refused Open set AutoCloseTime %v", read())
	}
	if got := srv.MatterDescribe().Reportable; !slices.Contains(got, valvedef.AttrAutoCloseTime) {
		t.Errorf("description Reportable = %v, want AutoCloseTime", got)
	}
}

// TestValveTimeSyncTakesTheNodesTime: a TS valve without a time leaves
// AutoCloseTime null, as connectedhomeip's SetAutoCloseTime
// (ValveConfigurationAndControlCluster.cpp:391-413) does while the node's
// TimeSynchronization has no time (IsValidUTCTime,
// valve-configuration-and-control-server/CodegenIntegration.cpp:46-58 at
// 043d5633); AttachMatterTime is its one input of the time, and a nil
// attach changes nothing.
func TestValveTimeSyncTakesTheNodesTime(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	h := fullyObservedHost()
	srv, err := valve.New(valve.Config{Version: versiontest.Profile(), Source: h, Features: valvedef.FeatureTimeSync})
	if err != nil {
		t.Fatalf("TS without a time: %v, want a server", err)
	}
	read := func() any {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrAutoCloseTime)
		return v
	}
	open := func() {
		t.Helper()
		if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Value: 60}}); err != nil {
			t.Fatal(err)
		}
	}
	open()
	if v := read(); v != nil {
		t.Errorf("AutoCloseTime without a time = %v, want null", v)
	}
	srv.AttachMatterTime(nil)
	open()
	if v := read(); v != nil {
		t.Errorf("AutoCloseTime after a nil attach = %v, want null", v)
	}
	srv.AttachMatterTime(func() (uint32, bool) { return 1000, true })
	open()
	if want := uint64(1060) * 1_000_000; read() != want {
		t.Errorf("AutoCloseTime on the node's time = %v, want %d", read(), want)
	}
	srv.AttachMatterTime(func() (uint32, bool) { return 2000, true })
	open()
	if want := uint64(2060) * 1_000_000; read() != want {
		t.Errorf("AutoCloseTime after a second attach = %v, want %d", read(), want)
	}
}

// TestValveAutoCloseTimeFollowsTheMatterTime ports chip's UpdateAutoCloseTime
// (ValveConfigurationAndControlCluster.cpp:415-423 at 043d5633), which the
// reference application's UTCTimeAvailabilityChanged calls
// (examples/all-clusters-app/linux/ValveControlDelegate.cpp:70-73): when
// the Matter time moves, AutoCloseTime moves with it, RemainingDuration
// ahead — also for an opening that began without a time — and stays as it is
// without a time, while the valve does not count down, or without TS.
func TestValveAutoCloseTimeFollowsTheMatterTime(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	h := fullyObservedHost() // RemainingDuration 120
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: h, Features: valvedef.FeatureTimeSync}))
	read := func() any {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrAutoCloseTime)
		return v
	}
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Value: 600}}); err != nil {
		t.Fatal(err)
	}
	srv.MatterTimeChanged() // no time attached
	if v := read(); v != nil {
		t.Fatalf("AutoCloseTime without a time = %v, want null", v)
	}
	now, synced := uint32(1000), false
	srv.AttachMatterTime(func() (uint32, bool) { return now, synced })
	srv.MatterTimeChanged() // not synchronized
	if v := read(); v != nil {
		t.Fatalf("AutoCloseTime without a synchronized time = %v, want null", v)
	}
	synced = true
	srv.MatterTimeChanged()
	if want := uint64(1120) * 1_000_000; read() != want {
		t.Errorf("AutoCloseTime once the time arrives = %v, want %d", read(), want)
	}
	now = 5000
	srv.MatterTimeChanged()
	if want := uint64(5120) * 1_000_000; read() != want {
		t.Errorf("AutoCloseTime after the time moved = %v, want %d", read(), want)
	}
	h.remaining = 0
	now = 9000
	srv.MatterTimeChanged()
	h.remaining = 120
	if read() == uint64(9120)*1_000_000 {
		t.Error("a new AutoCloseTime was written while the valve did not count down")
	}
	plain := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost()}))
	plain.AttachMatterTime(func() (uint32, bool) { return 1000, true })
	plain.MatterTimeChanged()
	if v, ok := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrAutoCloseTime); ok && v != nil {
		t.Errorf("AutoCloseTime without TS = %v", v)
	}
}

// TestValveAutoCloseTimeWritersAreSerialised: Open, Close and
// MatterTimeChanged write AutoCloseTime one after the other (run with
// -race); once they are done, a last change of the time sets it from that
// time.
func TestValveAutoCloseTimeWritersAreSerialised(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: &lockedHost{h: fullyObservedHost()}, Features: valvedef.FeatureTimeSync}))
	var now atomic.Uint32
	now.Store(1000)
	srv.AttachMatterTime(func() (uint32, bool) { return now.Load(), true })
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 50 {
				switch (i + j) % 3 {
				case 0:
					_, _ = srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Value: 600}})
				case 1:
					now.Add(1)
					srv.MatterTimeChanged()
				default:
					_, _ = srv.MatterInvoke(ctx, valvedef.CmdClose, nil)
				}
			}
		}()
	}
	wg.Wait()
	now.Store(7000)
	srv.MatterTimeChanged()
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrAutoCloseTime); v != uint64(7120)*1_000_000 {
		t.Errorf("AutoCloseTime after the writers = %v, want %d", v, uint64(7120)*1_000_000)
	}
}

// lockedHost is a fakeHost safe for concurrent commands.
type lockedHost struct {
	mu sync.Mutex
	h  *fakeHost
}

func (l *lockedHost) CurrentState(context.Context) (valvedef.ValveStateEnum, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.CurrentState(context.Background())
}

func (l *lockedHost) TargetState(context.Context) (valvedef.ValveStateEnum, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.TargetState(context.Background())
}

func (l *lockedHost) OpenDuration(context.Context) (uint32, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.OpenDuration(context.Background())
}

func (l *lockedHost) RemainingDuration(context.Context) (uint32, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.RemainingDuration(context.Background())
}

func (l *lockedHost) DefaultOpenDuration(context.Context) (uint32, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.DefaultOpenDuration(context.Background())
}

func (l *lockedHost) SetDefaultOpenDuration(ctx context.Context, seconds *uint32) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.SetDefaultOpenDuration(ctx, seconds)
}

func (l *lockedHost) Open(ctx context.Context, req valvedef.OpenRequest) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.Open(ctx, req)
}

func (l *lockedHost) Close(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.Close(ctx)
}
