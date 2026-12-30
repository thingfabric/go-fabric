// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	pscfgdef "thingfabric.dev/go-fabric/cluster/spec/powersourceconfiguration"
	"thingfabric.dev/go-fabric/datatype"
)

// TestPowerSourceConfigurationSources pins the list rules: the host's
// order, at most six entries (power-source-configuration-server.cpp
// :41, :72-73), and the read-time provider replacing the constructed list.
func TestPowerSourceConfigurationSources(t *testing.T) {
	t.Parallel()
	read := func(p *PowerSourceConfiguration) []datatype.EndpointNumber {
		t.Helper()
		v, ok := p.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), pscfgdef.AttrSources)
		l, isList := v.([]datatype.EndpointNumber)
		if !ok || !isList {
			t.Fatalf("Sources = %#v (%v)", v, ok)
		}
		return l
	}
	p, err := NewPowerSourceConfiguration(PowerSourceConfigurationConfig{Version: versiontest.Profile(), Sources: []datatype.EndpointNumber{9, 2, 7, 4, 5, 6, 8}})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(p); !slices.Equal(got, []datatype.EndpointNumber{9, 2, 7, 4, 5, 6}) {
		t.Errorf("Sources = %v, want the first six in the given order", got)
	}
	empty, err := NewPowerSourceConfiguration(PowerSourceConfigurationConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(empty); got == nil || len(got) != 0 {
		t.Errorf("empty Sources = %#v, want an empty list", got)
	}
	ids := []datatype.EndpointNumber{12}
	p.SetSourcesProvider(func(_ context.Context) []datatype.EndpointNumber { return ids })
	if got := read(p); !slices.Equal(got, []datatype.EndpointNumber{12}) {
		t.Errorf("provided Sources = %v", got)
	}
	ids = []datatype.EndpointNumber{1, 2, 3, 4, 5, 6, 7, 8}
	if got := read(p); len(got) != PowerSourceConfigurationMaxSources {
		t.Errorf("provided Sources = %v, want six", got)
	}
	p.SetSourcesProvider(nil)
	if got := read(p); len(got) != 6 || got[0] != 9 {
		t.Errorf("Sources after the provider is removed = %v", got)
	}
	if _, ok := (pscfgSource{p}).MatterAttribute(context.Background(), pscfgdef.AttrSources+1); ok {
		t.Error("the source answered an attribute other than Sources")
	}
	if _, err := p.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), pscfgdef.AttrSources, []datatype.EndpointNumber{1}); err == nil {
		t.Error("Sources write accepted")
	}
}
