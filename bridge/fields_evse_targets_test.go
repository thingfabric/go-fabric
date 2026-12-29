// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package bridge

// White-box test for connectedhomeip's TC-EEVSE-2.3 step 19 on the wire: the generated
// decoder does not refuse the eleventh ChargingTarget of a day at the
// model's `max 10`, so the EnergyEvse server's own check answers, as
// chip's handler does (EnergyEvseCluster.cpp:633-634, ResourceExhausted)
// — a deliberate divergence from matter.js, which validates the request
// first (CommandInvokeResponse.ts:490-493) and answers ConstraintError
// (notes/parity/by_design.md BD-chip-EVSE-TargetsServerHeld).

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

func TestSetTargetsEleventhTargetIsServerJudged(t *testing.T) {
	t.Parallel()
	added := int64(25000000)
	for name, c := range map[string]struct {
		targets int
		status  contract.Status
	}{
		"eleven targets: the server's RESOURCE_EXHAUSTED": {11, contract.StatusResourceExhausted},
		"ten targets: applied":                            {10, contract.StatusSuccess},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			targets := make([]evse.ChargingTargetStruct, 0, c.targets)
			for i := range c.targets {
				targets = append(targets, evse.ChargingTargetStruct{TargetTimeMinutesPastMidnight: uint16(60 + 120*i), AddedEnergy: &added})
			}
			req := evse.SetTargetsRequest{ChargingTargetSchedules: []evse.ChargingTargetScheduleStruct{{DayOfWeekForSequence: 0x40, ChargingTargets: slices.Clip(targets)}}}
			enc := tlv.NewEncoder()
			req.EncodeTLV(enc, tlv.AnonymousTag())
			raw, err := enc.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			dec := tlv.NewDecoder(raw)
			el, err := dec.Next()
			if err != nil {
				t.Fatal(err)
			}
			fields, ok, err := decodeByDefinition(spec.DefinitionsOf(versiontest.Profile()), im.WildcardCommandPath{Cluster: evse.ClusterID, Command: evse.CmdSetTargets}, dec, el)
			if !ok || err != nil {
				t.Fatalf("decodeByDefinition: ok %t, %v; want the request decoded for the server", ok, err)
			}
			srv, err := energy.NewEnergyEvse(energy.EvseConfig{Version: versiontest.Profile(), Features: evse.FeatureChargingPreferences})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(srv.Close)
			_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.CmdSetTargets, fields)
			if c.status == contract.StatusSuccess {
				if err != nil {
					t.Fatalf("SetTargets: %v; want applied", err)
				}
				return
			}
			var sce im.StatusCodeError
			if !errors.As(err, &sce) || sce.MatterStatusCode() != c.status {
				t.Errorf("SetTargets: %v; want status 0x%02X", err, c.status)
			}
		})
	}
}
