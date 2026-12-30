// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"testing"

	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func servedIdentifyType(t *testing.T, ep *Endpoint) identifydef.IdentifyTypeEnum {
	t.Helper()
	v, ok := ep.identifyServer().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), identifydef.AttrIdentifyType)
	if !ok {
		t.Fatal("IdentifyType not served")
	}
	return identifydef.IdentifyTypeEnum(v.(uint8))
}

// TestSpecIdentifyTypeIsServed: the endpoint's Identify serves
// Spec.IdentifyType; a reassembly that states another type for the key
// serves it once committed — the outgoing topology keeps the former server
// until then — and a type outside IdentifyTypeEnum refuses the assembly.
// An endpoint built without the assembler serves its own IdentifyType.
func TestSpecIdentifyTypeIsServed(t *testing.T) {
	t.Parallel()
	a := c3Assembler(t)
	// AssemblePending: the topology's state is written at its Commit.
	assemble := func(typ identifydef.IdentifyTypeEnum) (*Topology, *Endpoint, error) {
		s := flowSpec(StringKey("a"), "Flow")
		s.IdentifyType = typ
		topo, err := a.AssemblePending(context.Background(), []Snapshot{{Scope: "s", Endpoints: []Spec{s}}})
		if err != nil {
			return nil, nil, err
		}
		for _, ep := range topo.Endpoints {
			if ep.SourceKey != nil && ep.SourceKey.String() == "a" {
				return topo, ep, nil
			}
		}
		t.Fatal("key a not assembled")
		return nil, nil, nil
	}
	firstTopo, first, err := assemble(identifydef.IdentifyTypeLightOutput)
	if err != nil {
		t.Fatal(err)
	}
	firstTopo.Commit()
	if got := servedIdentifyType(t, first); got != identifydef.IdentifyTypeLightOutput {
		t.Fatalf("first assembly serves %d, want LightOutput", got)
	}
	topo, next, err := assemble(identifydef.IdentifyTypeDisplay)
	if err != nil {
		t.Fatal(err)
	}
	if got := servedIdentifyType(t, next); got != identifydef.IdentifyTypeLightOutput {
		t.Fatalf("before the commit the key serves %d, want LightOutput still", got)
	}
	topo.Commit()
	if got := servedIdentifyType(t, next); got != identifydef.IdentifyTypeDisplay {
		t.Fatalf("after the commit the key serves %d, want Display", got)
	}
	if got := servedIdentifyType(t, first); got != identifydef.IdentifyTypeDisplay {
		t.Fatalf("the outgoing endpoint serves %d, want the key's Display", got)
	}
	if _, _, err := assemble(identifydef.IdentifyTypeActuator + 1); err == nil {
		t.Fatal("an IdentifyType outside IdentifyTypeEnum was assembled")
	}
	bare := &Endpoint{Version: versiontest.Profile(), IdentifyType: identifydef.IdentifyTypeAudibleBeep}
	if got := servedIdentifyType(t, bare); got != identifydef.IdentifyTypeAudibleBeep {
		t.Fatalf("a bare endpoint serves %d, want AudibleBeep", got)
	}
}
