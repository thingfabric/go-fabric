// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
)

func p10fSnapshot(label string, version uint32) []endpoint.Snapshot {
	return []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
		StableKey: endpoint.StringKey("a"), DeviceType: 0x0306, FriendlyName: "Friendly",
		NodeLabel: label, ConfigurationVersion: version, Measurement: g10Flow{},
	}}}}
}

func p10fAssembler(t *testing.T) *endpoint.Assembler {
	t.Helper()
	asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return asm
}

// TestFirstStateServesItsRestoreBeforeCommit (P10S-fsm-7101): a bridge
// serves the topology AssemblePending returned before it commits it, so a
// key's first state — private until its install — carries the restored
// NodeLabel and ConfigurationVersion from the assembly on; a raise made
// before the commit is not lowered by it. A refused pending topology of a
// key already served leaves what that key serves.
func TestFirstStateServesItsRestoreBeforeCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	asm := p10fAssembler(t)
	topo, err := asm.AssemblePending(ctx, p10fSnapshot("Stored", 7))
	if err != nil {
		t.Fatal(err)
	}
	ep := g10EndpointA(t, topo)
	if l, v := ep.NodeLabel(), ep.ConfigurationVersion(); l != "Stored" || v != 7 {
		t.Fatalf("before Commit: NodeLabel=%q ConfigurationVersion=%d, want \"Stored\" / 7", l, v)
	}
	if got, err := ep.IncreaseConfigurationVersion(context.Background()); err != nil || got != 8 {
		t.Fatalf("a raise before Commit returned %d, want 8", got)
	}
	topo.Commit()
	if l, v := ep.NodeLabel(), ep.ConfigurationVersion(); l != "Stored" || v != 8 {
		t.Fatalf("after Commit: NodeLabel=%q ConfigurationVersion=%d, want \"Stored\" / 8 (the raise kept)", l, v)
	}

	refused, err := asm.AssemblePending(ctx, p10fSnapshot("Other", 20))
	if err != nil {
		t.Fatal(err)
	}
	_ = refused // never committed: the bridge refused it
	if l, v := ep.NodeLabel(), ep.ConfigurationVersion(); l != "Stored" || v != 8 {
		t.Errorf("after a refused pending topology: NodeLabel=%q ConfigurationVersion=%d, want \"Stored\" / 8", l, v)
	}
}

// TestVoidCommitKeepsTheFirstStateRestore (P10S-fsm-7102): one assembler,
// one committer. A host assembly begun between AssemblePending and Commit
// voids the commit, so the pending topology's new key stays unregistered —
// but the topology already served still answers the key's restored
// NodeLabel and ConfigurationVersion.
func TestVoidCommitKeepsTheFirstStateRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	asm := p10fAssembler(t)
	served, err := asm.AssemblePending(ctx, p10fSnapshot("Stored", 7))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := asm.Assemble(ctx, nil); err != nil { // a host's own assembly in between
		t.Fatal(err)
	}
	served.Commit() // void
	ep := g10EndpointA(t, served)
	if l, v := ep.NodeLabel(), ep.ConfigurationVersion(); l != "Stored" || v != 7 {
		t.Errorf("after a void commit: NodeLabel=%q ConfigurationVersion=%d, want \"Stored\" / 7", l, v)
	}
}
