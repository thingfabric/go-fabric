// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/node"
)

// TestTermsAndConditionsFlag: --tc-required enables the register row and
// states version 1 with acknowledgement bit 1, and the root's
// GeneralCommissioning then serves the TC feature with those values;
// without the flag neither the row nor the feature is there.
func TestTermsAndConditionsFlag(t *testing.T) {
	t.Parallel()
	if tc := termsAndConditions(flags{}); tc != nil {
		t.Fatalf("no flag: terms %+v, want nil", tc)
	}
	p, err := surfacePolicies(flags{matterVersion: "1.6"})
	if err != nil || p.Extensions.Has(termsAndConditionsRow) {
		t.Fatalf("no flag: extensions %v, %v; want no %s", p.Extensions.IDs(), err, termsAndConditionsRow)
	}

	f := flags{matterVersion: "1.6", tcRequired: true}
	tc := termsAndConditions(f)
	if tc == nil || tc.Version != 1 || tc.Acknowledgements != 1 || tc.UpdateDeadline != nil {
		t.Fatalf("--tc-required: terms %+v, want version 1, acknowledgements 1, no deadline", tc)
	}
	p, err = surfacePolicies(f)
	if err != nil || !p.Extensions.Has(termsAndConditionsRow) {
		t.Fatalf("--tc-required: extensions %v, %v; want %s", p.Extensions.IDs(), err, termsAndConditionsRow)
	}

	read := func(n *node.Node, attr datatype.AttributeID) any {
		t.Helper()
		for _, s := range n.Root().Servers() {
			if s.MatterDescribe().ID != gencommdef.ClusterID {
				continue
			}
			v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
			if !ok {
				t.Fatalf("GeneralCommissioning serves no attribute 0x%04X", attr)
			}
			return v
		}
		t.Fatal("the root serves no GeneralCommissioning")
		return nil
	}
	off := testNode(t, newFleet(at16), filepath.Join(t.TempDir(), "off.db"))
	if fm := read(off, spec.AttrFeatureMap); fm != uint32(0) {
		t.Errorf("without --tc-required: GeneralCommissioning FeatureMap = %v, want 0", fm)
	}
	// The devices are composed under the node's policies (compose's
	// devices.surface).
	devices := newFleet(at16)
	devices.surface = p
	on := testNodeWith(t, devices, filepath.Join(t.TempDir(), "on.db"), func(cfg *node.Config) {
		cfg.Commissioning.TermsAndConditions = termsAndConditions(f)
		cfg.Surface = p
	})
	if fm := read(on, spec.AttrFeatureMap); fm != uint32(gencommdef.FeatureTermsAndConditions) {
		t.Errorf("--tc-required: GeneralCommissioning FeatureMap = %v, want TC", fm)
	}
	if v := read(on, gencommdef.AttrTcMinRequiredVersion); v != uint16(1) {
		t.Errorf("TCMinRequiredVersion = %v (%T), want 1", v, v)
	}
	if v := read(on, gencommdef.AttrTcAcknowledgementsRequired); v != true {
		t.Errorf("TCAcknowledgementsRequired = %v, want true before any acceptance", v)
	}
}
