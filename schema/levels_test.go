// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/script/levelgen/leveltable"
)

// TestLevelsGeneratedFileIsCurrent regenerates schema/levels_gen.go in
// memory from parity/levels/*.json and requires the committed file to
// equal it, and the last level to know every element of the pin.
func TestLevelsGeneratedFileIsCurrent(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	files, err := leveltable.Load(filepath.Join(root, "parity", "levels"))
	if err != nil {
		t.Fatal(err)
	}
	pin, err := leveltable.LoadPin(filepath.Join(root, "parity", "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := leveltable.CheckPin(files, pin); err != nil {
		t.Fatal(err)
	}
	previews, err := leveltable.Previews(root)
	if err != nil {
		t.Fatal(err)
	}
	want, err := leveltable.GoSource(files, previews)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "schema", "levels_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("schema/levels_gen.go is stale: run `go run ./script/levelgen` and read the diff")
	}
}

// TestLevelsSnapshotHash holds LevelsSnapshotSHA256 to the level files.
func TestLevelsSnapshotHash(t *testing.T) {
	t.Parallel()
	files, err := leveltable.Load(filepath.Join(moduleRoot(t), "parity", "levels"))
	if err != nil {
		t.Fatal(err)
	}
	if got := leveltable.Hash(files); got != schema.LevelsSnapshotSHA256 {
		t.Errorf("level files SHA-256 %s, generated constant %s: regenerate with `go run ./script/levelgen`", got, schema.LevelsSnapshotSHA256)
	}
}

// TestLevelsEndAtThePin: the levels ascend, and the last that is of no version
// in preview is the pin's revision (parity/schema.json matter.revision).
func TestLevelsEndAtThePin(t *testing.T) {
	t.Parallel()
	var snap struct {
		Matter struct {
			Revision string `json:"revision"`
		} `json:"matter"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &snap); err != nil {
		t.Fatal(err)
	}
	ls := schema.Levels()
	complete := slices.DeleteFunc(slices.Clone(ls), func(l schema.Level) bool {
		return slices.ContainsFunc(schema.VersionProfiles(), func(p *schema.VersionProfile) bool { return p.Preview() && p.Level() == l })
	})
	if len(complete) == 0 || string(complete[len(complete)-1]) != snap.Matter.Revision {
		t.Fatalf("Levels() = %v, the pin's revision %q must be last", ls, snap.Matter.Revision)
	}
	for i := 1; i < len(ls); i++ {
		if leveltable.CompareLevels(string(ls[i-1]), string(ls[i])) >= 0 {
			t.Errorf("Levels() not ascending at %s, %s", ls[i-1], ls[i])
		}
	}
}

// TestLevelAccessors reads elements whose history the level files show:
// Thermostat (0x0201) SCH (bit 3) up to 1.4.2 and not after, TEVT (bit
// 9) from 1.6.0.
func TestLevelAccessors(t *testing.T) {
	t.Parallel()
	const thermostat = 0x0201
	sch := schema.ClusterFeatureLevels(thermostat, 3)
	for _, c := range []struct {
		l    schema.Level
		want bool
	}{{"1.4", true}, {"1.4.1", true}, {"1.4.2", true}, {"1.5.1", false}, {"1.6.0", false}, {"1.6.1", false}} {
		if got := sch.Has(c.l); got != c.want {
			t.Errorf("SCH at %s = %v, want %v", c.l, got, c.want)
		}
	}
	if got := schema.ClusterFeatureLevels(thermostat, 9).Levels(); !slices.Equal(got, []schema.Level{"1.6.0", "1.6.1", "1.7"}) {
		t.Errorf("TEVT levels = %v, want [1.6.0 1.6.1 1.7]", got)
	}
	if schema.LevelSet(0xFF).Has("0.1") {
		t.Error("an unknown level is in no set")
	}
	all := schema.ClusterLevels(thermostat)
	if len(all.Levels()) != len(schema.Levels()) {
		t.Errorf("Thermostat levels = %v", all.Levels())
	}
	if !schema.ClusterAttributeLevels(thermostat, 0x0000).Has("1.4") ||
		!schema.ClusterRequestCommandLevels(thermostat, 0x00).Has("1.4") ||
		!schema.ClusterEventLevels(thermostat, 0x00).Has("1.6.1") ||
		!schema.DeviceTypeLevels(0x0301).Has("1.4") {
		t.Error("an element every level knows is missing")
	}
	// Thermostat command 2 is a request up to 1.4.2 and a response from
	// 1.6.0: the directed lookups keep them apart.
	req, resp := schema.ClusterRequestCommandLevels(thermostat, 2), schema.ClusterResponseCommandLevels(thermostat, 2)
	if got := req.Levels(); len(got) != 3 || got[0] != "1.4" || got[2] != "1.4.2" {
		t.Errorf("request 2 levels = %v, want [1.4 1.4.1 1.4.2]", got)
	}
	if got := resp.Levels(); !slices.Equal(got, []schema.Level{"1.6.0", "1.6.1", "1.7"}) {
		t.Errorf("response 2 levels = %v, want [1.6.0 1.6.1 1.7]", got)
	}
	if schema.ClusterLevels(0xFFFF_FFFF) != 0 || schema.ClusterFeatureLevels(0xFFFF_FFFF, 0) != 0 ||
		schema.ClusterAttributeLevels(0xFFFF_FFFF, 0) != 0 || schema.ClusterRequestCommandLevels(0xFFFF_FFFF, 0) != 0 ||
		schema.ClusterResponseCommandLevels(0xFFFF_FFFF, 0) != 0 ||
		schema.ClusterEventLevels(0xFFFF_FFFF, 0) != 0 {
		t.Error("an unknown cluster has no levels")
	}
	if r, ok := schema.ClusterRevisionAt(thermostat, "1.4"); !ok || r == 0 {
		t.Errorf("ClusterRevisionAt(Thermostat, 1.4) = %d, %v", r, ok)
	}
	if _, ok := schema.ClusterRevisionAt(thermostat, "0.1"); ok {
		t.Error("no revision at an unknown level")
	}
	// Groupcast (0x0065) is not in the 1.4 model (parity/levels, measured).
	if _, ok := schema.ClusterRevisionAt(0x0065, "1.4"); ok {
		t.Error("no revision where the cluster is absent")
	}
	if _, ok := schema.ClusterRevisionAt(0xFFFF_FFFF, "1.4"); ok {
		t.Error("no revision of an unknown cluster")
	}
	if got := schema.LevelSet(0xFF).Levels(); len(got) != len(schema.Levels()) {
		t.Errorf("bits beyond the levels: %v", got)
	}
}

// TestTheLevelOfAPreviewIsListed: the level of the version in preview is the
// last one, and what only that version has is in no other.
func TestTheLevelOfAPreviewIsListed(t *testing.T) {
	t.Parallel()
	next, levels := versiontest.Of("1.7").Level(), schema.Levels()
	if levels[len(levels)-1] != next {
		t.Fatalf("Levels is %v, want %s last", levels, next)
	}
	only := schema.ClusterLevels(0x0063) // ThermostatMode
	const onOff = 0x0006
	if got := schema.ClusterLevels(onOff); !got.Has(next) || len(got.Levels()) != len(levels) {
		t.Errorf("OnOff: at %s %t, listed levels %v", next, got.Has(next), got.Levels())
	}
	if !slices.Equal(only.Levels(), []schema.Level{next}) {
		t.Errorf("what only %s has is in the levels %v", next, only.Levels())
	}
	last := levels[len(levels)-2]
	was, _ := schema.ClusterRevisionAt(onOff, last)
	if r, ok := schema.ClusterRevisionAt(onOff, next); !ok || r != was+1 {
		t.Errorf("OnOff is at revision %d (%t) at %s, %d at %s", r, ok, next, was, last)
	}
}
