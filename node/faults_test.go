// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// staticFaults is a fault port whose lists never change.
type staticFaults contract.Faults

func (f staticFaults) MatterActiveFaults(context.Context) contract.Faults { return contract.Faults(f) }
func (staticFaults) OnMatterValueChanged(func(context.Context)) func()    { return func() {} }

// Config.Faults reaches the root GeneralDiagnostics: the three lists join
// its attribute list and serve the host's faults; without it they stay
// absent (issue 439).
func TestConfigFaultsServedByRootGeneralDiagnostics(t *testing.T) {
	served := func(n *Node) contract.ClusterServer {
		t.Helper()
		for _, s := range n.Root().Servers() {
			if s.MatterDescribe().ID == gendiagdef.ClusterID {
				return s
			}
		}
		t.Fatal("the root serves no GeneralDiagnostics")
		return nil
	}
	attrs := func(s contract.ClusterServer) []datatype.AttributeID {
		return s.MatterDescribe().Attributes
	}

	off := served(newMDNSTestNode(t, mdnsTestConfig(t)))
	if slices.Contains(attrs(off), gendiagdef.AttrActiveHardwareFaults) {
		t.Fatal("ActiveHardwareFaults listed without Config.Faults")
	}

	cfg := mdnsTestConfig(t)
	cfg.Faults = staticFaults{Hardware: []uint8{uint8(gendiagdef.HardwareFaultSensor)}}
	on := served(newMDNSTestNode(t, cfg))
	for _, a := range []datatype.AttributeID{gendiagdef.AttrActiveHardwareFaults, gendiagdef.AttrActiveRadioFaults, gendiagdef.AttrActiveNetworkFaults} {
		if !slices.Contains(attrs(on), a) {
			t.Fatalf("attribute 0x%04X not listed with Config.Faults", a)
		}
	}
	if _, ok := on.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), gendiagdef.AttrActiveHardwareFaults); !ok {
		t.Fatal("ActiveHardwareFaults not served")
	}
	if fm, _ := on.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm == nil {
		t.Fatal("no FeatureMap")
	}
}
