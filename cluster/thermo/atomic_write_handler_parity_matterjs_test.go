// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/thermostat/AtomicWriteHandlerTest.ts
// at 862ad75f: BeginWrite's command-level and per-attribute answers, the
// timeout, and a write held by another peer — Presets BUSY and, ported at
// b25ed960 (matter.js #4467), Schedules INVALID_IN_STATE.
//
// matter.js invokes on a MockServerNode as peers 1, 2 and 0 of one fabric
// (invokeAs); the port invokes over the wire from fabrictest pairs: the
// first peer is the commissioned pair's controller, a second peer a second
// controller commissioned onto its own fabric (another fabric index is
// another Atomic Writer, as another node id is), the PASE peer a PASE
// session in an open window. The ACL's privilege is fabrictest
// Pair.Grant. A refusal of the whole command is the *interaction.StatusError
// of the invoke (matter.js's cmd-status); a refusal per attribute is the
// AtomicResponse the device answers.
//
// The five cases of "CommitWrite of more than one attribute", which stage
// Schedules beside Presets, run in the package
// (atomic_commit_parity_matterjs_test.go). Not ported: the
// inherited-atomic-quality case (a TypeScript schema extension of a
// behavior class, which Go has no counterpart for: the quality comes from
// the generated definition).
package thermo_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
)

// The attributes of AtomicWriteHandlerTest.ts:46-52 at
// 2fc8945be.
const (
	nonAtomicAttribute       = tdef.AttrOccupiedHeatingSetpoint
	unsupportedAttribute     = 0xFFF0
	attributeListAttribute   = 0xFFFB
	nonAtomicManageAttribute = tdef.AttrSystemMode
)

// createNode is AtomicWriteHandlerTest.ts:183-188 and createNodeFor (:223-240)
// at 2fc8945be: the presets thermostat (:165-181, thermostatConfig,
// NumberOfPresets 5) with the controller at privilege.
func createNode(t *testing.T, privilege datatype.Privilege) *thermostatPair {
	t.Helper()
	p := commissionedThermostat(t, func(*fabrictest.Site) thermo.ThermostatConfig { return thermostatConfig(5, []tdef.PresetStruct{}) })
	if err := p.pair.Grant(parityCtx(t), privilege); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParityMatterJS_AtomicWriteHandlerTest(t *testing.T) {
	presets := []datatype.AttributeID{presetsAttribute}
	timeout := timeoutMs(5000)

	t.Run("rejects a second BeginWrite on the same cluster/endpoint with INVALID_IN_STATE (§7.15.6.4.1)", func(t *testing.T) {
		p := createNode(t, datatype.PrivilegeAdminister)
		ctx := parityCtx(t)
		first, err := p.atomicRequest(ctx, p.pair, beginWrite, presets, timeout)
		if err != nil {
			t.Fatal(err)
		}
		decodeAtomicResponse(t, first)
		_, err = p.atomicRequest(ctx, p.pair, beginWrite, presets, timeout)
		wantStatus(t, err, contract.StatusInvalidInState)
	})

	t.Run("discards an abandoned atomic write when the timeout expires (§7.15.6.4.1 step 3.5.3)", func(t *testing.T) {
		p := createNode(t, datatype.PrivilegeAdminister)
		ctx := parityCtx(t)
		first, err := p.atomicRequest(ctx, p.pair, beginWrite, presets, timeout)
		if err != nil {
			t.Fatal(err)
		}
		decodeAtomicResponse(t, first)

		p.site.Fake().Advance(5001 * time.Millisecond)

		second, err := p.atomicRequest(ctx, p.pair, beginWrite, presets, timeout)
		if err != nil {
			t.Fatal(err)
		}
		decodeAtomicResponse(t, second)
	})

	t.Run("returns INVALID_COMMAND for a non-atomic attribute in BeginWrite (§7.15.6.4.1 step 3.1.2)", func(t *testing.T) {
		p := createNode(t, datatype.PrivilegeAdminister)
		r, err := p.atomicRequest(parityCtx(t), p.pair, beginWrite, []datatype.AttributeID{nonAtomicAttribute}, timeout)
		if err != nil {
			t.Fatal(err)
		}
		wantAtomic(t, decodeAtomicResponse(t, r), contract.StatusFailure,
			[]tdef.AtomicAttributeStatusStruct{{AttributeId: nonAtomicAttribute, StatusCode: contract.StatusInvalidCommand}}, nil)
	})

	t.Run("returns UNSUPPORTED_ACCESS ahead of INVALID_COMMAND for an inaccessible non-atomic attribute (§7.15.6.4.1 step 3.1.1)", func(t *testing.T) {
		p := createNode(t, datatype.PrivilegeOperate)
		r, err := p.atomicRequest(parityCtx(t), p.pair, beginWrite, []datatype.AttributeID{nonAtomicManageAttribute}, timeout)
		if err != nil {
			t.Fatal(err)
		}
		wantAtomic(t, decodeAtomicResponse(t, r), contract.StatusFailure,
			[]tdef.AtomicAttributeStatusStruct{{AttributeId: nonAtomicManageAttribute, StatusCode: contract.StatusUnsupportedAccess}}, nil)
	})

	t.Run("checks the whole request before the per-attribute statuses of a BeginWrite (§7.15.6.4)", func(t *testing.T) {
		t.Run("returns INVALID_COMMAND for an attribute the server does not support", func(t *testing.T) {
			p := createNode(t, datatype.PrivilegeAdminister)
			_, err := p.atomicRequest(parityCtx(t), p.pair, beginWrite, []datatype.AttributeID{presetsAttribute, unsupportedAttribute}, timeout)
			wantStatus(t, err, contract.StatusInvalidCommand)
		})

		t.Run("returns INVALID_COMMAND for a missing timeout while another peer holds the attribute", func(t *testing.T) {
			p := createNode(t, datatype.PrivilegeAdminister)
			ctx := parityCtx(t)
			if _, err := p.atomicRequest(ctx, p.pair, beginWrite, presets, timeout); err != nil {
				t.Fatal(err)
			}
			second := p.secondPeer(t)
			_, err := p.atomicRequest(ctx, second, beginWrite, presets, nil)
			wantStatus(t, err, contract.StatusInvalidCommand)
		})

		t.Run("returns INVALID_COMMAND for a PASE session, whose Atomic Writer ID is invalid, while another peer holds the attribute", func(t *testing.T) {
			p := createNode(t, datatype.PrivilegeAdminister)
			ctx := parityCtx(t)
			if _, err := p.atomicRequest(ctx, p.pair, beginWrite, presets, timeout); err != nil {
				t.Fatal(err)
			}
			if err := p.pair.Device.OpenWindow(ctx, 0); err != nil {
				t.Fatal(err)
			}
			pase, err := p.site.AddController(fabrictest.ControllerOptions{FabricID: 2, NodeID: 0x2222}).PASE(ctx, p.pair.Device)
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.atomicRequest(ctx, pase, beginWrite, presets, timeout)
			wantStatus(t, err, contract.StatusInvalidCommand)
		})

		t.Run("returns INVALID_COMMAND ahead of INVALID_IN_STATE for an unsupported attribute from a peer holding a write", func(t *testing.T) {
			p := createNode(t, datatype.PrivilegeAdminister)
			ctx := parityCtx(t)
			if _, err := p.atomicRequest(ctx, p.pair, beginWrite, presets, timeout); err != nil {
				t.Fatal(err)
			}
			_, err := p.atomicRequest(ctx, p.pair, beginWrite, []datatype.AttributeID{unsupportedAttribute}, timeout)
			wantStatus(t, err, contract.StatusInvalidCommand)
		})

		t.Run("reports a global attribute as supported but not atomic", func(t *testing.T) {
			p := createNode(t, datatype.PrivilegeAdminister)
			r, err := p.atomicRequest(parityCtx(t), p.pair, beginWrite, []datatype.AttributeID{attributeListAttribute}, timeout)
			if err != nil {
				t.Fatal(err)
			}
			wantAtomic(t, decodeAtomicResponse(t, r), contract.StatusFailure,
				[]tdef.AtomicAttributeStatusStruct{{AttributeId: attributeListAttribute, StatusCode: contract.StatusInvalidCommand}}, nil)
		})
	})

	// matter.js answers BUSY for Presets alone (answersBusyToOtherPeer,
	// AtomicWriteHandler.ts:54-56); Schedules answer INVALID_IN_STATE, as in
	// connectedhomeip (ThermostatSchedules::WriteAttribute,
	// ThermostatClusterSchedules.cpp:573-575).
	t.Run("rejects a Schedules write held by a different peer with INVALID_IN_STATE", func(t *testing.T) {
		// createPresetsAndSchedulesNode (AtomicWriteHandlerTest.ts:191-221 at 2fc8945be):
		// the presets thermostat with one Heat schedule type of two schedules
		// with setpoints.
		p := commissionedThermostat(t, func(*fabrictest.Site) thermo.ThermostatConfig {
			cfg := thermostatConfig(5, []tdef.PresetStruct{})
			cfg.Features |= tdef.FeatureMatterScheduleConfiguration
			cfg.ScheduleTypes = []tdef.ScheduleTypeStruct{{SystemMode: tdef.SystemModeHeat, NumberOfSchedules: 2, ScheduleTypeFeatures: tdef.ScheduleTypeFeaturesSupportsSetpoints}}
			cfg.NumberOfSchedules, cfg.NumberOfScheduleTransitions = 2, 2
			return cfg
		})
		if err := p.pair.Grant(parityCtx(t), datatype.PrivilegeAdminister); err != nil {
			t.Fatal(err)
		}
		decodeAtomicResponse(t, func() interaction.Result {
			r, err := p.atomicRequest(parityCtx(t), p.pair, beginWrite, []datatype.AttributeID{tdef.AttrSchedules}, timeout)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}())
		second := p.secondPeer(t)
		statuses := p.writeSchedulesUnchecked(t, second, []tdef.ScheduleStruct{})
		if len(statuses) != 1 || statuses[0] != contract.StatusInvalidInState {
			t.Errorf("write statuses %v, want one INVALID_IN_STATE", statuses)
		}
	})

	// For Presets matter.js answers BUSY (answersBusyToOtherPeer,
	// AtomicWriteHandler.ts:54-56), as step 15 of connectedhomeip's
	// TC-TSTAT-4.2 expects (write_presets, TC_TSTAT_4_2.py:606).
	t.Run("rejects a write to Presets held by a different peer with BUSY", func(t *testing.T) {
		p := createNode(t, datatype.PrivilegeAdminister)
		ctx := parityCtx(t)
		first, err := p.atomicRequest(ctx, p.pair, beginWrite, presets, timeout)
		if err != nil {
			t.Fatal(err)
		}
		decodeAtomicResponse(t, first)

		second := p.secondPeer(t)
		statuses, err := p.writePresets(ctx, second, []tdef.PresetStruct{})
		if err != nil {
			t.Fatal(err)
		}
		if len(statuses) != 1 || statuses[0].Status != contract.StatusBusy || statuses[0].Path.Attribute != presetsAttribute ||
			statuses[0].Path.HasListIndex || statuses[0].Path.ListAppend {
			t.Errorf("write statuses %+v, want one BUSY for Presets without a list index", statuses)
		}
	})
}
