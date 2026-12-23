// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/node/SetRegulatoryConfigSideEffectTest.ts
// at effbe2151: a SetRegulatoryConfig that fails validation — Outdoor on an
// Indoor-only node — answers ValueOutsideRange and leaves
// BasicInformation.Location as it was.
//
// matter.js invokes on a MockServerNode in a command context without
// fabric; the port invokes over a PASE session (fabrictest
// Controller.PASE) to an uncommissioned node whose LocationCapability is
// Indoor (node.Commissioning.IndoorOnly), as matter.js's
// IndoorOnlyCommissioning sets it (SetRegulatoryConfigSideEffectTest.ts:12-14
// at effbe2151).
package node_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

func TestSetRegulatoryConfigSideEffectParity(t *testing.T) {
	t.Parallel()
	t.Run("does not write BasicInformation.location when newRegulatoryConfig validation fails", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		u := site.UncommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Configure: func(cfg *node.Config) {
			cfg.Commissioning.IndoorOnly = true
		}}})
		ctx := parityCtx(t)
		p, err := u.Controller.PASE(ctx, u.Device)
		if err != nil {
			t.Fatal(err)
		}
		// FAILSAFE_LENGTH_S (packages/node/src/testing/node-helpers.ts:104).
		if _, err := fabrictest.Invoke(ctx, p, cmdPath(0, gencomm.ClusterID, gencomm.CmdArmFailSafe).Endpoint, spec.CustomRequest{Cluster: cmdPath(0, gencomm.ClusterID, gencomm.CmdArmFailSafe).Cluster, Command: cmdPath(0, gencomm.ClusterID, gencomm.CmdArmFailSafe).Command, Fields: gencomm.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 1}}); err != nil {
			t.Fatal(err)
		}
		location := attrPath(0, basicinfo.ClusterID, basicinfo.AttrLocation)
		before, err := fabrictest.Read(ctx, p, location)
		if err != nil {
			t.Fatal(err)
		}
		// Refused for the location type, which the Indoor capability does not
		// allow; with DE a location that is written nevertheless shows.
		res, err := fabrictest.Invoke(ctx, p, cmdPath(0, gencomm.ClusterID, gencomm.CmdSetRegulatoryConfig).Endpoint, spec.CustomRequest{Cluster: cmdPath(0, gencomm.ClusterID, gencomm.CmdSetRegulatoryConfig).Cluster, Command: cmdPath(0, gencomm.ClusterID, gencomm.CmdSetRegulatoryConfig).Command, Fields: gencomm.SetRegulatoryConfigRequest{
			NewRegulatoryConfig: gencomm.RegulatoryLocationTypeOutdoor, CountryCode: "DE", Breadcrumb: 2,
		}})
		if err != nil {
			t.Fatal(err)
		}
		var resp gencomm.SetRegulatoryConfigResponse
		if err := resp.DecodeTLV(res.Fields); err != nil || resp.ErrorCode != gencomm.CommissioningErrorValueOutsideRange {
			t.Fatalf("SetRegulatoryConfig response %+v, %v, want ValueOutsideRange", resp, err)
		}
		after, err := fabrictest.Read(ctx, p, location)
		if err != nil {
			t.Fatal(err)
		}
		if after.Value.El.String != before.Value.El.String {
			t.Fatalf("Location %q after the refused SetRegulatoryConfig, was %q", after.Value.El.String, before.Value.El.String)
		}
	})
}
