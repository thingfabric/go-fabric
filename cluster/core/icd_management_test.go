// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

var icdEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// icdStore is a memstore with fabrics 1 and 2.
func icdStore(t *testing.T) *memstore.Store {
	t.Helper()
	st := memstore.New()
	for i := range 2 {
		b := byte(i + 1)
		if _, err := st.AddFabric(t.Context(), store.FabricRecord{
			FabricID: datatype.FabricID(b), RootPublicKey: bytes.Repeat([]byte{b}, 65), RootCert: []byte{b}, VendorID: 0xFFF1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// icdInvokeCtx is a command's context on fabric, with privilege granted.
func icdInvokeCtx(fabric datatype.FabricIndex, privilege datatype.Privilege) context.Context {
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true})
	ctx = im.WithCommandPath(ctx, im.ConcreteCommandPath{Endpoint: 0, Cluster: icddef.ClusterID})
	return im.WithAuthority(ctx, func(_ datatype.EndpointNumber, _ datatype.ClusterID, want datatype.Privilege) contract.Status {
		if want <= privilege {
			return contract.StatusSuccess
		}
		return contract.StatusUnsupportedAccess
	})
}

const (
	privManage     = datatype.PrivilegeManage
	privAdminister = datatype.PrivilegeAdminister
)

func icdKey(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }

func icdStatus(err error) contract.Status {
	var se im.StatusCodeError
	if errors.As(err, &se) {
		return se.MatterStatusCode()
	}
	return 0
}

func newICDServer(t *testing.T, cfg core.ICDManagementConfig) *core.ICDManagement {
	t.Helper()
	s, err := core.NewICDManagement(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	return s
}

func icdSit() *icddef.OperatingModeEnum {
	m := icddef.OperatingModeSit
	return &m
}

func TestICDManagementConfigValidate(t *testing.T) {
	t.Parallel()
	litFeatures := icddef.FeatureCheckInProtocolSupport | icddef.FeatureUserActiveModeTrigger | icddef.FeatureLongIdleTimeSupport
	for _, tc := range []struct {
		name string
		cfg  core.ICDManagementConfig
		ok   bool
	}{
		{"defaults", core.ICDManagementConfig{Version: versiontest.Profile()}, true},
		{"idle shorter than active", core.ICDManagementConfig{Version: versiontest.Profile(), IdleModeDuration: 1, ActiveModeDuration: 5000}, false},
		{"backoff shorter than idle", core.ICDManagementConfig{Version: versiontest.Profile(), IdleModeDuration: 3600, MaximumCheckInBackoff: 1800}, false},
		{"idle beyond 64800", core.ICDManagementConfig{Version: versiontest.Profile(), IdleModeDuration: 64801, MaximumCheckInBackoff: 64801}, false},
		{"LITS without CIP", core.ICDManagementConfig{Version: versiontest.Profile(), Features: icddef.FeatureLongIdleTimeSupport, ActiveModeThreshold: 5000, OperatingMode: icdSit()}, false},
		{"DSLS without LITS", core.ICDManagementConfig{Version: versiontest.Profile(), Features: icddef.FeatureCheckInProtocolSupport | icddef.FeatureDynamicSitLitSupport}, false},
		{"LIT threshold under 5 s", core.ICDManagementConfig{Version: versiontest.Profile(), Features: litFeatures, ActiveModeThreshold: 1000, OperatingMode: icdSit()}, false},
		{"LIT threshold exactly 5 s", core.ICDManagementConfig{Version: versiontest.Profile(), Features: litFeatures, ActiveModeThreshold: 5000, OperatingMode: icdSit()}, true},
		{"LIT without OperatingMode", core.ICDManagementConfig{Version: versiontest.Profile(), Features: litFeatures, ActiveModeThreshold: 5000}, false},
		{"UAT hint needing an instruction", core.ICDManagementConfig{Version: versiontest.Profile(), Features: icddef.FeatureCheckInProtocolSupport | icddef.FeatureUserActiveModeTrigger, UserActiveModeTriggerHint: icddef.UserActiveModeTriggerResetButtonSeconds}, false},
		{"UAT hint without instruction need", core.ICDManagementConfig{Version: versiontest.Profile(), Features: icddef.FeatureCheckInProtocolSupport | icddef.FeatureUserActiveModeTrigger, UserActiveModeTriggerHint: icddef.UserActiveModeTriggerPowerCycle}, true},
		{"UAT instruction too long", core.ICDManagementConfig{Version: versiontest.Profile(), Features: icddef.FeatureCheckInProtocolSupport | icddef.FeatureUserActiveModeTrigger, UserActiveModeTriggerInstruction: string(make([]byte, 129))}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.cfg.Validate()
			if tc.ok != (err == nil) {
				t.Fatalf("Validate = %v, want ok %v", err, tc.ok)
			}
			if err != nil && !errors.Is(err, core.ErrICDManagementConfig) {
				t.Fatalf("%v does not wrap ErrICDManagementConfig", err)
			}
			if _, nerr := core.NewICDManagement(tc.cfg); (nerr == nil) != tc.ok {
				t.Fatalf("NewICDManagement = %v", nerr)
			}
		})
	}
}

func TestICDManagementDefaults(t *testing.T) {
	t.Parallel()
	s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile()})
	for attr, want := range map[datatype.AttributeID]any{
		icddef.AttrIdleModeDuration:          uint32(1),
		icddef.AttrActiveModeDuration:        uint32(300),
		icddef.AttrActiveModeThreshold:       uint16(300),
		icddef.AttrClientsSupportedPerFabric: uint16(1),
		icddef.AttrMaximumCheckInBackoff:     uint32(1),
		icddef.AttrIcdCounter:                uint32(0),
		spec.AttrFeatureMap:                  uint32(icddef.FeatureCheckInProtocolSupport),
	} {
		if v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); !ok || v != want {
			t.Errorf("attribute 0x%04X = %v (%v), want %v", attr, v, ok, want)
		}
	}
	if _, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), icddef.AttrOperatingMode); ok {
		t.Error("OperatingMode served without LITS")
	}
	if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), icddef.AttrIdleModeDuration, uint32(2)); err == nil {
		t.Error("write accepted")
	}
	if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFF, nil); err == nil {
		t.Error("unknown command accepted")
	}
	if !slices.Contains(s.MatterDescribe().AcceptedCommands, icddef.CmdStayActiveRequest) || !slices.Contains(s.MatterDescribe().GeneratedCommands, icddef.CmdRegisterClientResponse) {
		t.Errorf("commands %v / %v", s.MatterDescribe().AcceptedCommands, s.MatterDescribe().GeneratedCommands)
	}
	if len(s.MatterDescribe().Attributes) == 0 || len(s.MatterDescribe().Reportable) == 0 {
		t.Error("no attributes listed")
	}
}

// icdRecorder is a Check-In send that records what it sent.
type icdRecorder struct {
	mu   sync.Mutex
	sent []icd.CheckInRequest
}

func (r *icdRecorder) send(_ context.Context, req icd.CheckInRequest) (bool, error) {
	r.mu.Lock()
	r.sent = append(r.sent, req)
	r.mu.Unlock()
	return true, nil
}

func (r *icdRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

// icdWaitFor lets the case's synctest bubble settle and fails unless cond
// holds: the server's Check-In passes run on its goroutines over the fake
// clock, so a settled bubble is their final word until the test moves it.
// It must run inside synctest.Test.
func icdWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	synctest.Wait()
	if !cond() {
		t.Fatalf("the server settled without %s", what)
	}
}

func TestICDManagementRegistrationLifecycle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := icdStore(t)
		rec := &icdRecorder{}
		cfg := core.ICDManagementConfig{
			Version:          versiontest.Profile(),
			IdleModeDuration: 4, MaximumCheckInBackoff: 4, ActiveModeDuration: 2000, ActiveModeThreshold: 1000,
			ClientsSupportedPerFabric: 2, Store: st, Clock: inflight.WithGroup(clocktest.New(icdEpoch), inflight.New("icd-test")),
		}
		work := inflight.Of(cfg.Clock)
		s := newICDServer(t, cfg)
		s.SetCheckInSender(rec.send)
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		// Start enters active mode, which runs a Check-In pass in the
		// background (activeEntered). Drain it before registering: a pass that
		// runs after the registrations below answers them, and the back-off
		// then suppresses the wake's Check-Ins this test counts.
		icdWaitFor(t, "the start-time Check-In pass", func() bool { return !work.Busy() })
		if c := s.Counter(); c == nil || c.Value() <= icd.BootBump {
			t.Fatalf("counter %v", c)
		}
		persisted, ok, err := st.LoadICDCounter(t.Context())
		if err != nil || !ok || persisted != s.Counter().Value() {
			t.Fatalf("persisted counter %d %v %v", persisted, ok, err)
		}

		admin := icdInvokeCtx(1, privAdminister)
		reg := func(ctx context.Context, node datatype.NodeID, k []byte, vk *[]byte, ct icddef.ClientTypeEnum) error {
			_, err := s.MatterInvoke(ctx, icddef.CmdRegisterClient, icddef.RegisterClientRequest{
				CheckInNodeId: node, MonitoredSubject: uint64(node), Key: k, VerificationKey: vk, ClientType: ct,
			})
			return err
		}
		if err := reg(admin, 0x10, icdKey(1), nil, icddef.ClientTypePermanent); err != nil {
			t.Fatal(err)
		}
		if err := reg(admin, 0x11, icdKey(2), nil, icddef.ClientTypePermanent); err != nil {
			t.Fatal(err)
		}
		if err := reg(admin, 0x12, icdKey(3), nil, icddef.ClientTypePermanent); icdStatus(err) != contract.StatusResourceExhausted {
			t.Fatalf("third registration = %v", err)
		}
		if err := reg(icdInvokeCtx(2, privManage), 0x20, icdKey(4), nil, icddef.ClientTypeEphemeral); err != nil {
			t.Fatal(err)
		}
		// A Manage update needs the stored key.
		manage := icdInvokeCtx(1, privManage)
		wrong, right := icdKey(9), icdKey(1)
		if err := reg(manage, 0x10, icdKey(5), &wrong, icddef.ClientTypePermanent); icdStatus(err) != contract.StatusFailure {
			t.Fatalf("wrong verification key = %v", err)
		}
		if err := reg(manage, 0x10, icdKey(5), nil, icddef.ClientTypePermanent); icdStatus(err) != contract.StatusFailure {
			t.Fatalf("missing verification key = %v", err)
		}
		if err := reg(manage, 0x10, icdKey(5), &right, icddef.ClientTypePermanent); err != nil {
			t.Fatal(err)
		}
		if got := s.Registrations(1); len(got) != 2 || !bytes.Equal(got[0].Key, icdKey(5)) {
			t.Fatalf("fabric 1 registrations %+v", got)
		}

		// The fabric-filtered read lists one fabric, the unfiltered one every
		// fabric whole; on the wire the dispatcher reduces another fabric's
		// entry to its index
		// (TestParityMatterJS_RegisteredClientOfAnotherFabricWithoutSensitiveFields).
		filtered, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), icddef.AttrRegisteredClients)
		if l := filtered.(spec.List[icddef.MonitoringRegistrationStruct]); len(l) != 1 || l[0].CheckInNodeId != 0x20 {
			t.Fatalf("filtered %+v", l)
		}
		unfiltered, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}), icddef.AttrRegisteredClients)
		l := unfiltered.(spec.List[icddef.MonitoringRegistrationStruct])
		if len(l) != 3 || l[0].FabricIndex != 1 || l[2].CheckInNodeId != 0x20 {
			t.Fatalf("unfiltered %+v", l)
		}
		wire := wireEntries(t, readWire(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}), t, s, icddef.AttrRegisteredClients))
		if len(wire) != 3 || !slices.Equal(wire[0].tags, []uint32{0xFE}) || wire[0].fabric != 1 || len(wire[2].tags) == 1 {
			t.Fatalf("unfiltered on the wire %+v", wire)
		}

		// A wake sends one Check-In per Permanent client, post-increment.
		before, sent := s.Counter().Value(), rec.count()
		s.EnterIdleMode()
		s.RequestActiveMode()
		icdWaitFor(t, "two Check-Ins", func() bool { return rec.count() == sent+2 })
		icdWaitFor(t, "the pass to finish", func() bool { return !work.Busy() })
		_ = s.Stop(t.Context())
		if got := s.Counter().Value(); got != before+2 {
			t.Fatalf("counter %d, want %d", got, before+2)
		}

		// Unregister: Manage with the key, NOT_FOUND for an unknown client.
		if _, err := s.MatterInvoke(manage, icddef.CmdUnregisterClient, icddef.UnregisterClientRequest{CheckInNodeId: 0x99}); icdStatus(err) != contract.StatusNotFound {
			t.Fatalf("unknown client = %v", err)
		}
		vk := icdKey(2)
		if _, err := s.MatterInvoke(manage, icddef.CmdUnregisterClient, icddef.UnregisterClientRequest{CheckInNodeId: 0x11, VerificationKey: &vk}); err != nil {
			t.Fatal(err)
		}

		// A new server on the same store restores the registrations.
		again := newICDServer(t, cfg)
		if err := again.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := again.Registrations(1); len(got) != 1 || got[0].CheckInNodeID != 0x10 {
			t.Fatalf("restored %+v", got)
		}
		if again.Counter().Value() <= s.Counter().Value() {
			t.Fatalf("counter did not advance across a restart: %d after %d", again.Counter().Value(), s.Counter().Value())
		}

		// Fabric removal drops the fabric's registrations.
		if err := st.RemoveFabric(t.Context(), 2); err != nil {
			t.Fatal(err)
		}
		if err := again.MatterDropFabric(t.Context(), 2); err != nil {
			t.Fatalf("MatterDropFabric: %v", err)
		}
		if got := again.Registrations(2); len(got) != 0 {
			t.Fatalf("fabric 2 kept %+v", got)
		}
	})
}

func TestICDManagementPrunesDepartedFabrics(t *testing.T) {
	t.Parallel()
	st := icdStore(t)
	if err := st.ReplaceICDRegistrations(t.Context(), 2, []store.ICDRegistration{{CheckInNodeID: 0x1234, MonitoredSubject: 0x1234, Key: icdKey(7)}}); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveFabric(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), Store: st, Clock: clocktest.New(icdEpoch)})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if regs, _ := st.ListICDRegistrations(t.Context()); len(regs) != 0 {
		t.Fatalf("persisted %+v", regs)
	}
}

func TestICDManagementOperatingMode(t *testing.T) {
	t.Parallel()
	feat := icddef.FeatureCheckInProtocolSupport | icddef.FeatureUserActiveModeTrigger | icddef.FeatureLongIdleTimeSupport
	s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), Features: feat | icddef.FeatureDynamicSitLitSupport, ActiveModeThreshold: 5000, OperatingMode: icdSit(), Clock: clocktest.New(icdEpoch)})
	changed := 0
	s.SetOnOperatingModeChanged(func(_ context.Context) { changed++ })
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := s.Advertisement(); a.Mode != icddef.OperatingModeSit || a.OmitIdleInterval || a.ActiveThreshold != 5*time.Second {
		t.Fatalf("advertisement %+v", a)
	}
	if err := s.SetOperatingMode(context.Background(), icddef.OperatingModeLit); err != nil {
		t.Fatal(err)
	}
	if a := s.Advertisement(); a.Mode != icddef.OperatingModeLit || !a.OmitIdleInterval || changed != 1 {
		t.Fatalf("forced LIT %+v, %d changes", a, changed)
	}
	if err := s.WithdrawForcedOperatingMode(context.Background()); err != nil || s.OperatingMode() != icddef.OperatingModeSit || changed != 2 {
		t.Fatalf("withdraw %v, mode %v, %d changes", err, s.OperatingMode(), changed)
	}

	plain := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), Features: feat, ActiveModeThreshold: 5000, OperatingMode: icdSit()})
	if err := plain.SetOperatingMode(context.Background(), icddef.OperatingModeLit); !errors.Is(err, core.ErrICDOperatingMode) {
		t.Fatalf("non-DSLS force = %v", err)
	}
	if err := plain.SetOperatingMode(context.Background(), icddef.OperatingModeSit); err != nil {
		t.Fatalf("non-DSLS matching mode = %v", err)
	}
	if err := plain.WithdrawForcedOperatingMode(context.Background()); !errors.Is(err, core.ErrICDOperatingMode) {
		t.Fatalf("non-DSLS withdraw = %v", err)
	}
	cip := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile()})
	if err := cip.SetOperatingMode(context.Background(), icddef.OperatingModeLit); !errors.Is(err, core.ErrICDOperatingMode) {
		t.Fatalf("CIP-only force = %v", err)
	}
}

func TestICDManagementStayActiveAndEvents(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(icdEpoch)
	s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), IdleModeDuration: 4, MaximumCheckInBackoff: 4, ActiveModeDuration: 2000, ActiveModeThreshold: 1000, Clock: fake})
	var mu sync.Mutex
	var events []string
	unsubscribe := s.OnModeEvent(func(_ context.Context, e core.ICDModeEvent) {
		mu.Lock()
		events = append(events, e.String())
		mu.Unlock()
	})
	defer unsubscribe()
	stay := func(ms uint32) uint32 {
		t.Helper()
		resp, err := s.MatterInvoke(icdInvokeCtx(1, privManage), icddef.CmdStayActiveRequest, icddef.StayActiveRequestRequest{StayActiveDuration: ms})
		if err != nil {
			t.Fatal(err)
		}
		return resp.(icddef.StayActiveResponse).PromisedActiveDuration
	}
	if got := stay(20); got != 20 {
		t.Fatalf("stopped server promised %d", got)
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.EnterIdleMode()
	if got := stay(10); got != 2000 {
		t.Fatalf("short request promised %d", got)
	}
	fake.Advance(2 * time.Second)
	s.NoteActivity()
	s.TriggerUserActiveMode()
	mu.Lock()
	got := slices.Clone(events)
	mu.Unlock()
	if !slices.Equal(got, []string{"activeModeEntered", "idleModeEntered", "activeModeEntered", "mayEnterIdleMode"}) {
		t.Fatalf("events %v", got)
	}
	if s.Mode() != icd.ModeActive {
		t.Fatal(s.Mode())
	}
}

// TestICDManagementStayActiveMaximum — without a maximum a StayActiveRequest
// is granted as matter.js grants it (IcdManagementServer.ts:617-624 at
// 2fc8945be), with one it holds the device active for that long at most and
// the response says so; a maximum under the 30 s the command guarantees is
// refused.
func TestICDManagementStayActiveMaximum(t *testing.T) {
	t.Parallel()
	const request = 3_600_000
	for _, tc := range []struct {
		name          string
		limit, promis uint32
	}{
		{name: "none", promis: request},
		{name: "30 s", limit: 30_000, promis: 30_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(icdEpoch)
			s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), IdleModeDuration: 4, MaximumCheckInBackoff: 4, ActiveModeDuration: 2000, MaximumStayActiveDuration: tc.limit, Clock: fake})
			if err := s.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			var quiet atomic.Bool
			defer s.OnModeEvent(func(_ context.Context, e core.ICDModeEvent) {
				quiet.Store(quiet.Load() || e == core.ICDMayEnterIdleMode)
			})()
			resp, err := s.MatterInvoke(icdInvokeCtx(1, privManage), icddef.CmdStayActiveRequest, icddef.StayActiveRequestRequest{StayActiveDuration: request})
			if err != nil {
				t.Fatal(err)
			}
			if got := resp.(icddef.StayActiveResponse).PromisedActiveDuration; got != tc.promis {
				t.Fatalf("promised %d ms, want %d", got, tc.promis)
			}
			fake.Advance(31 * time.Second)
			if quiet.Load() != (tc.limit != 0) {
				t.Fatalf("the active window ended within 31 s: %v", quiet.Load())
			}
		})
	}
	cfg := core.ICDManagementConfig{Version: versiontest.Profile(), MaximumStayActiveDuration: 29_999}
	if err := cfg.Validate(); !errors.Is(err, core.ErrICDManagementConfig) {
		t.Fatalf("a maximum under 30 s: %v", err)
	}
}

func TestICDManagementRefusals(t *testing.T) {
	t.Parallel()
	s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile()})
	if _, err := s.MatterInvoke(icdInvokeCtx(0, privAdminister), icddef.CmdRegisterClient, icddef.RegisterClientRequest{Key: icdKey(1)}); icdStatus(err) != contract.StatusUnsupportedAccess {
		t.Fatalf("no fabric = %v", err)
	}
	for _, cmd := range []datatype.CommandID{icddef.CmdRegisterClient, icddef.CmdUnregisterClient, icddef.CmdStayActiveRequest} {
		if _, err := s.MatterInvoke(icdInvokeCtx(1, privAdminister), cmd, "junk"); icdStatus(err) != contract.StatusInvalidCommand {
			t.Errorf("command 0x%02X with junk = %v", cmd, err)
		}
	}
}

// TestICDVerificationKeyLengthIsTheHandlersToJudge: a VerificationKey of
// the wrong length reaches the handler, as matter.js relaxes the field's
// "16" constraint on RegisterClient and UnregisterClient and leaves such a key
// to #assertMayModify, which finds it unequal
// (IcdManagementServer.ts:59-74 at 2fc8945be): an Administrator's key is
// ignored, a Manage caller's mismatch is FAILURE (:756-763). The stored Key
// keeps its bound.
func TestICDVerificationKeyLengthIsTheHandlersToJudge(t *testing.T) {
	short := []byte{1, 2, 3, 4, 5}
	var reg icddef.RegisterClientRequest
	if err := reg.DecodeTLV(encodeNode(t, icddef.RegisterClientRequest{CheckInNodeId: 1, MonitoredSubject: 1, Key: icdKey(1), VerificationKey: &short})); err != nil {
		t.Fatalf("RegisterClient with a 5-byte VerificationKey: %v", err)
	}
	var unreg icddef.UnregisterClientRequest
	if err := unreg.DecodeTLV(encodeNode(t, icddef.UnregisterClientRequest{CheckInNodeId: 1, VerificationKey: &short})); err != nil {
		t.Fatalf("UnregisterClient with a 5-byte VerificationKey: %v", err)
	}
	if err := reg.DecodeTLV(encodeNode(t, icddef.RegisterClientRequest{CheckInNodeId: 1, MonitoredSubject: 1, Key: short})); err == nil {
		t.Fatal("RegisterClient with a 5-byte Key decoded")
	}

	cfg := core.ICDManagementConfig{
		Version:          versiontest.Profile(),
		IdleModeDuration: 4, MaximumCheckInBackoff: 4, ActiveModeDuration: 2000, ActiveModeThreshold: 1000,
		ClientsSupportedPerFabric: 2, Store: icdStore(t), Clock: inflight.WithGroup(clocktest.New(icdEpoch), inflight.New("icd-vk-test")),
	}
	s := newICDServer(t, cfg)
	admin, manage := icdInvokeCtx(1, privAdminister), icdInvokeCtx(1, privManage)
	if _, err := s.MatterInvoke(admin, icddef.CmdRegisterClient, icddef.RegisterClientRequest{CheckInNodeId: 0x10, MonitoredSubject: 0x10, Key: icdKey(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MatterInvoke(manage, icddef.CmdUnregisterClient, icddef.UnregisterClientRequest{CheckInNodeId: 0x10, VerificationKey: &short}); icdStatus(err) != contract.StatusFailure {
		t.Errorf("Manage with a 5-byte VerificationKey = %v, want FAILURE", err)
	}
	if _, err := s.MatterInvoke(admin, icddef.CmdUnregisterClient, icddef.UnregisterClientRequest{CheckInNodeId: 0x10, VerificationKey: &short}); err != nil {
		t.Errorf("Administer with a 5-byte VerificationKey = %v, want the key ignored", err)
	}
}

// TestICDManagementInstructionServedOnlyWhenSet: with the
// UserActiveModeTrigger feature, UserActiveModeTriggerInstruction is in
// AttributeList and readable only when the host gave an instruction.
// Mirrors matter.js packages/model/src/standard/elements/
// icd-management.element.ts:62-65 at 2fc8945be (conformance "desc", no
// default) and packages/node/src/behavior/cluster/ValidatedElements.ts:
// 247-279 (an attribute whose state holds no value, :252, is not an element
// of the endpoint).
func TestICDManagementInstructionServedOnlyWhenSet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		instruction string
		served      bool
	}{{"", false}, {"Press the button", true}} {
		s := newICDServer(t, core.ICDManagementConfig{
			Version:                          versiontest.Profile(),
			Features:                         icddef.FeatureCheckInProtocolSupport | icddef.FeatureUserActiveModeTrigger,
			UserActiveModeTriggerHint:        icddef.UserActiveModeTriggerPowerCycle,
			UserActiveModeTriggerInstruction: tc.instruction,
		})
		if got := slices.Contains(s.MatterDescribe().Attributes, icddef.AttrUserActiveModeTriggerInstruction); got != tc.served {
			t.Errorf("instruction %q: AttributeList lists UserActiveModeTriggerInstruction %v, want %v", tc.instruction, got, tc.served)
		}
		v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), icddef.AttrUserActiveModeTriggerInstruction)
		if ok != tc.served || (ok && v != tc.instruction) {
			t.Errorf("instruction %q: read (%v, %v), want served %v", tc.instruction, v, ok, tc.served)
		}
	}
}

// TestICDRegisterClientHoldsClientTypeToItsEnum: a RegisterClient whose
// ClientType ClientTypeEnum does not define is refused with
// CONSTRAINT_ERROR and registers nothing, an existing entry included.
// matter.js does not refuse the value in the request (its request schema
// holds an enum to its type only, packages/types/src/tlv/TlvOfModel.ts:221-223
// at 2fc8945be); the refusal comes when the entry enters the
// RegisteredClients state (IcdManagementServer.ts:572-583,
// ListManager.ts:374-382 and :423-435, the enum validator
// packages/node/src/behavior/state/validation/ValueValidator.ts:162-183 —
// UnknownEnumValueError, Status.ConstraintError
// (packages/protocol/src/action/errors.ts:99-103)).
func TestICDRegisterClientHoldsClientTypeToItsEnum(t *testing.T) {
	t.Parallel()
	s := newICDServer(t, core.ICDManagementConfig{
		Version:          versiontest.Profile(),
		IdleModeDuration: 4, MaximumCheckInBackoff: 4, ActiveModeDuration: 2000, ActiveModeThreshold: 1000,
		ClientsSupportedPerFabric: 2, Store: icdStore(t),
	})
	admin := icdInvokeCtx(1, privAdminister)
	reg := func(node datatype.NodeID, ct icddef.ClientTypeEnum) error {
		_, err := s.MatterInvoke(admin, icddef.CmdRegisterClient, icddef.RegisterClientRequest{
			CheckInNodeId: node, MonitoredSubject: uint64(node), Key: icdKey(1), ClientType: ct,
		})
		return err
	}
	if err := reg(0x10, 7); icdStatus(err) != contract.StatusConstraintError {
		t.Fatalf("RegisterClient with ClientType 7 = %v, want CONSTRAINT_ERROR", err)
	}
	if got := s.Registrations(1); len(got) != 0 {
		t.Fatalf("registrations after the refusal = %+v, want none", got)
	}
	if err := reg(0x10, icddef.ClientTypeEphemeral); err != nil {
		t.Fatal(err)
	}
	if err := reg(0x10, 2); icdStatus(err) != contract.StatusConstraintError {
		t.Fatalf("re-registration with ClientType 2 = %v, want CONSTRAINT_ERROR", err)
	}
	if got := s.Registrations(1); len(got) != 1 || uint8(got[0].ClientType) != uint8(icddef.ClientTypeEphemeral) {
		t.Fatalf("registrations after the refused update = %+v, want the Ephemeral entry unchanged", got)
	}
}

// TestICDModeObserversInOrder: the mode observers run in the order they were
// added, outside the server's lock, and one that panics does not keep an
// event from the others.
func TestICDModeObserversInOrder(t *testing.T) {
	t.Parallel()
	s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), IdleModeDuration: 4, MaximumCheckInBackoff: 4, ActiveModeDuration: 2000, ActiveModeThreshold: 1000, Clock: clocktest.New(icdEpoch)})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	var got []int
	for i := range 12 {
		s.OnModeEvent(func(ctx context.Context, _ core.ICDModeEvent) {
			got = append(got, i)
			_, _ = s.MatterRead(ctx, icddef.AttrIdleModeDuration) // takes the server's lock
			if i == 3 {
				panic("an observer's own")
			}
		})
	}
	s.EnterIdleMode()
	if !slices.IsSorted(got) || len(got) != 12 {
		t.Errorf("observers ran in the order %v", got)
	}
}
