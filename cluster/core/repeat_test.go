// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	mstore "thingfabric.dev/go-fabric/store"
)

// TestGeneralCommissioningRepeatKeepsTheDataVersion: a command that leaves
// the Breadcrumb and the regulatory configuration as they are does not
// advance the DataVersion, nor does the end of a fail-safe that found the
// Breadcrumb at zero.
func TestGeneralCommissioningRepeatKeepsTheDataVersion(t *testing.T) {
	t.Parallel()
	for name, op := range map[string]func(t *testing.T, r *failSafeLog){
		"SetRegulatoryConfig": func(t *testing.T, r *failSafeLog) {
			t.Helper()
			req := gencommdef.SetRegulatoryConfigRequest{NewRegulatoryConfig: gencommdef.RegulatoryLocationTypeOutdoor, CountryCode: "DE", Breadcrumb: 7}
			if _, err := r.gc.MatterInvoke(rigCASE(), gencommdef.CmdSetRegulatoryConfig, req); err != nil {
				t.Fatal(err)
			}
		},
		"ArmFailSafe": func(t *testing.T, r *failSafeLog) {
			t.Helper()
			r.invokeArm(rigCASE(), t, 60, 7)
		},
		"arm and disarm": func(t *testing.T, r *failSafeLog) {
			t.Helper()
			r.invokeArm(rigCASE(), t, 60, 0)
			r.invokeArm(rigCASE(), t, 0, 0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newFailSafeLog(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
			changetest.Repeat(t, r.gc, func() { op(t, r) })
		})
	}
}

// TestUpdateFabricLabelRepeatKeepsTheDataVersion: a fabric given the label
// it has is answered OK, and nothing changed.
func TestUpdateFabricLabelRepeatKeepsTheDataVersion(t *testing.T) {
	t.Parallel()
	st := newFakeStore()
	idx, err := st.AddFabric(context.Background(), mstore.FabricRecord{FabricID: 1, Label: "one"})
	if err != nil {
		t.Fatal(err)
	}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
	if err != nil {
		t.Fatal(err)
	}
	changetest.Repeat(t, oc, func() {
		resp, err := oc.MatterInvoke(fabricCtx(idx), opcredsdef.CmdUpdateFabricLabel, opcredsdef.UpdateFabricLabelRequest{Label: "two"})
		if noc, ok := nocAnswerOf(resp); err != nil || !ok || noc.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
			t.Fatalf("UpdateFabricLabel = %#v, %v", resp, err)
		}
	})
}

func timeSyncCommands() map[string]struct {
	cmd    datatype.CommandID
	fields any
} {
	name := "Europe/Berlin"
	return map[string]struct {
		cmd    datatype.CommandID
		fields any
	}{
		"trusted source":    {tsdef.CmdSetTrustedTimeSource, tsdef.SetTrustedTimeSourceRequest{TrustedTimeSource: spec.ValueOf(tsdef.FabricScopedTrustedTimeSourceStruct{NodeId: 5, Endpoint: 1})}},
		"no trusted source": {tsdef.CmdSetTrustedTimeSource, tsdef.SetTrustedTimeSourceRequest{TrustedTimeSource: spec.NullOf[tsdef.FabricScopedTrustedTimeSourceStruct]()}},
		"time zone":         {tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600, Name: &name}}}},
		"DST offset":        {tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.NullOf[uint64]()}}}},
		"no DST offset":     {tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{}},
		"NTP server":        {tsdef.CmdSetDefaultNtp, tsdef.SetDefaultNtpRequest{DefaultNtp: spec.ValueOf("2001:db8::1")}},
	}
}

// TestTimeSynchronizationRepeatTellsNothing: a command that sets what the
// server holds reports no attribute.
func TestTimeSynchronizationRepeatTellsNothing(t *testing.T) {
	t.Parallel()
	for name, c := range timeSyncCommands() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone | tsdef.FeatureNtpClient | tsdef.FeatureTimeSyncClient})
			if err != nil {
				t.Fatal(err)
			}
			changetest.Repeat(t, srv, func() {
				if _, err := srv.MatterInvoke(fabricCtx(1), c.cmd, c.fields); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// TestTimeSynchronizationTellsWhatWasOwed: a source the store refused is
// served and not reported; the same source, once the store takes it, is.
func TestTimeSynchronizationTellsWhatWasOwed(t *testing.T) {
	t.Parallel()
	st := &refusingSettings{vals: map[string]string{}, fail: true}
	srv, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeSyncClient, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	var told []datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Attributes...) })
	set := timeSyncCommands()["trusted source"]
	for _, fail := range []bool{true, false, false} {
		st.fail = fail
		if _, err := srv.MatterInvoke(fabricCtx(1), set.cmd, set.fields); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(told, []datatype.AttributeID{tsdef.AttrTrustedTimeSource}) {
		t.Errorf("told of %v, want the TrustedTimeSource once", told)
	}
}
