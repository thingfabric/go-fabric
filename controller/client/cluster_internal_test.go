// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// shaped builds a cluster over values and analyses it, as the structure
// does for an endpoint that is not installed.
func shaped(id uint32, values map[datatype.AttributeID]spec.Node) *Cluster {
	var mu sync.RWMutex
	p, _ := newTestPersister(&MemoryStore{}, 0, newManualClock())
	c := newCluster(&mu, versiontest.Profile(), datatype.ClusterID(id), newCache(p, 1, datatype.ClusterID(id), values, new(datatype.DataVersion(4))))
	c.readInput()
	if c.buildable() {
		c.current = c.analyse()
		c.injected = c.current
	}
	return c
}

// TestClusterNames: known, named and unknown clusters
// (PeerBehavior.ts:399-401, :426-427).
func TestClusterNames(t *testing.T) {
	t.Parallel()
	for id, want := range map[uint32]string{0x0006: "OnOff", 0x0035: "ThreadNetworkDiagnostics", 0xFFF1FC01: "Cluster$fff1fc01"} {
		c := shaped(id, nil)
		// Every snapshot cluster has a generated definition (ADR 0013);
		// only the unknown one has none.
		if c.Name() != want || c.ID() != datatype.ClusterID(id) || (c.Definition() != nil) != (id != 0xFFF1FC01) {
			t.Errorf("0x%X: %q definition %v", id, c.Name(), c.Definition() != nil)
		}
	}
	if unknownName("attr", datatype.AttributeID(0x7001)) != "attr$7001" {
		t.Fatal(unknownName("attr", datatype.AttributeID(0x7001)))
	}
}

// TestClusterShape: the inputs `attributeListReported` and its neighbours
// (ClientStructure.ts:901-944) and the analysis of PeerBehavior.ts:422-467
// and :478-507.
func TestClusterShape(t *testing.T) {
	t.Parallel()
	c := shaped(uint32(onoff.ClusterID), map[datatype.AttributeID]spec.Node{
		onoff.AttrOnOff:               boolNode(true),
		0x7001:                        uintNode(1),
		spec.AttrClusterRevision:      uintNode(6),
		spec.AttrFeatureMap:           uintNode(uint64(onoff.FeatureLighting)),
		spec.AttrAttributeList:        listNode(0, 0x7001, 0xFFFD, 0xFFFC, 0xFFFB),
		spec.AttrAcceptedCommandList:  listNode(2, 1, 0, 0x80),
		spec.AttrGeneratedCommandList: listNode(),
	})
	if !c.Ready() || c.Revision() != 6 || c.FeatureMap() != uint32(onoff.FeatureLighting) || !reflect.DeepEqual(c.Features(), []string{"LT"}) {
		t.Fatalf("ready %v revision %d features %#x %v", c.Ready(), c.Revision(), c.FeatureMap(), c.Features())
	}
	if !c.AttributeListReported() || !reflect.DeepEqual(c.AttributeList(), []datatype.AttributeID{0, 0x7001, 0xFFFB, 0xFFFC, 0xFFFD}) {
		t.Fatalf("attribute list %v reported %v", c.AttributeList(), c.AttributeListReported())
	}
	if !reflect.DeepEqual(c.AcceptedCommands(), []datatype.CommandID{0, 1, 2, 0x80}) || len(c.GeneratedCommands()) != 0 {
		t.Fatalf("commands %v %v", c.AcceptedCommands(), c.GeneratedCommands())
	}
	attrs, cmds := c.Extra()
	if !reflect.DeepEqual(attrs, []datatype.AttributeID{0x7001}) || !reflect.DeepEqual(cmds, []datatype.CommandID{0x80}) {
		t.Fatalf("extra %v %v", attrs, cmds)
	}
	if !c.Supports(onoff.AttrOnOff) || c.Supports(onoff.AttrOnTime) || !c.Supports(spec.AttrEventList) || !c.SupportsCommand(onoff.CmdToggle) || c.SupportsCommand(onoff.CmdOnWithTimedOff) {
		t.Fatal("support")
	}
	if v, ok := c.Version(); !ok || v != 4 {
		t.Fatalf("version %d %v", v, ok)
	}

	// An empty AttributeList falls back to the ids received
	// (ClientStructure.ts:922-930, `received`); a revision below 1 is none, so
	// the model's stands (PeerBehavior.ts:429-434).
	e := shaped(uint32(onoff.ClusterID), map[datatype.AttributeID]spec.Node{onoff.AttrOnOff: boolNode(false), spec.AttrAttributeList: listNode(), spec.AttrClusterRevision: uintNode(0)})
	if rev, _ := schema.ClusterRevision(onoff.ClusterID); e.AttributeListReported() || !reflect.DeepEqual(e.AttributeList(), []datatype.AttributeID{0, 0xFFFB, 0xFFFD}) || e.Revision() != rev {
		t.Fatalf("fallback %v revision %d", e.AttributeList(), e.Revision())
	}

	// Nothing useful: no shape (ClientStructure.ts:946-953).
	n := shaped(uint32(onoff.ClusterID), nil)
	attrs, cmds = n.Extra()
	if n.Ready() || n.Revision() != 0 || n.FeatureMap() != 0 || n.Features() != nil || n.AttributeList() != nil || n.AttributeListReported() ||
		n.AcceptedCommands() != nil || n.GeneratedCommands() != nil || attrs != nil || cmds != nil || n.Supports(0) || n.SupportsCommand(0) {
		t.Fatal("an empty cluster has a shape")
	}

	// A cluster served by a hand-written core server: its definition-only
	// definition names its features, and its defined attribute is no
	// extra (ADR 0013).
	a := shaped(0x001F, map[datatype.AttributeID]spec.Node{spec.AttrFeatureMap: uintNode(0b101), spec.AttrAttributeList: listNode(0, 0x7001, 0xFFFC)})
	attrs, cmds = a.Extra()
	if !reflect.DeepEqual(a.Features(), []string{"EXTS", "AUX"}) || !reflect.DeepEqual(attrs, []datatype.AttributeID{0x7001}) || cmds != nil {
		t.Fatalf("definition-only cluster features %v extra %v %v", a.Features(), attrs, cmds)
	}
	// An unknown cluster: no features, every listed id extra.
	u := shaped(0xFFF1FC01, map[datatype.AttributeID]spec.Node{spec.AttrFeatureMap: uintNode(1), spec.AttrAttributeList: listNode(0, 0xFFFC), spec.AttrAcceptedCommandList: listNode(3)})
	attrs, cmds = u.Extra()
	if u.Features() != nil || u.FeatureMap() != 1 || !reflect.DeepEqual(attrs, []datatype.AttributeID{0}) || !reflect.DeepEqual(cmds, []datatype.CommandID{3}) || !u.Supports(0) {
		t.Fatalf("unknown cluster features %v extra %v %v", u.Features(), attrs, cmds)
	}
}

// TestClusterDecoded: by definition, by global type, untyped, null, absent.
func TestClusterDecoded(t *testing.T) {
	t.Parallel()
	null := spec.Node{El: tlv.Element{Type: tlv.TypeNull, IsNull: true}}
	c := shaped(uint32(onoff.ClusterID), map[datatype.AttributeID]spec.Node{
		onoff.AttrOnOff:          boolNode(true),
		onoff.AttrStartUpOnOff:   null,
		0x7001:                   uintNode(1),
		spec.AttrAttributeList:   listNode(0, 0x7001),
		spec.AttrClusterRevision: uintNode(6),
	})
	if v, err := c.Decoded(onoff.AttrOnOff); err != nil || v != true {
		t.Fatalf("OnOff %v %v", v, err)
	}
	if v, err := c.Decoded(onoff.AttrStartUpOnOff); err != nil || v != nil {
		t.Fatalf("null %v %v", v, err)
	}
	if v, err := c.Decoded(spec.AttrAttributeList); err != nil || !reflect.DeepEqual(v, []any{uint64(0), uint64(0x7001)}) {
		t.Fatalf("AttributeList %v %v", v, err)
	}
	if v, err := c.Decoded(0x7001); !errors.Is(err, ErrUntyped) || v.(spec.Node).El.Uint != 1 {
		t.Fatalf("extra attribute %v %v", v, err)
	}
	if _, err := c.Decoded(onoff.AttrOnTime); !errors.Is(err, ErrNoValue) {
		t.Fatalf("absent %v", err)
	}
	// ThreadNetworkDiagnostics has a generated definition: its Channel
	// decodes by the definition, an extra attribute stays untyped.
	u := shaped(0x0035, map[datatype.AttributeID]spec.Node{0: uintNode(15), 0x7001: uintNode(1), spec.AttrClusterRevision: uintNode(3)})
	if v, err := u.Decoded(0); err != nil || v == nil {
		t.Fatalf("ThreadNetworkDiagnostics.Channel %v %v", v, err)
	}
	if _, err := u.Decoded(0x7001); !errors.Is(err, ErrUntyped) {
		t.Fatalf("extra attribute of ThreadNetworkDiagnostics %v", err)
	}
	if v, err := u.Decoded(spec.AttrClusterRevision); err != nil || v != uint64(3) {
		t.Fatalf("global of ThreadNetworkDiagnostics %v %v", v, err)
	}
}

// TestEveryGeneratedClusterIsKnown: known.go links every generated
// definition, so spec.Lookup knows each cluster the generator emits.
func TestEveryGeneratedClusterIsKnown(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../../cluster/spec/*/definition_gen.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no generated definitions (%v)", err)
	}
	re := regexp.MustCompile(`ClusterID\s+datatype\.ClusterID\s*=\s*0x([0-9A-Fa-f]+)`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m := re.FindSubmatch(b)
		if m == nil {
			t.Fatalf("%s states no ClusterID", f)
		}
		id, _ := strconv.ParseUint(string(m[1]), 16, 32)
		if spec.DefinitionsOf(versiontest.Profile()).Cluster(datatype.ClusterID(id)) == nil {
			t.Errorf("%s (0x%04X) is not linked: add it to known.go", filepath.Dir(f), id)
		}
	}
}
