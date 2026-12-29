// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"slices"
	"strings"
	"testing"
)

// TestBodyRefusesAnUnknownClassification: a device type's
// classification is stated as its schema.DeviceClass constant; one the
// generator does not know stops the generation rather than slipping
// through as a string.
func TestBodyRefusesAnUnknownClassification(t *testing.T) {
	t.Parallel()
	shared := testGenerator(t)
	snap := *shared[0].snap
	snap.DeviceTypes = slices.Clone(shared[0].snap.DeviceTypes)
	for i, dt := range snap.DeviceTypes {
		if dt.Name == "DimmableLight" {
			novel := *dt
			novel.Classification = "novel"
			snap.DeviceTypes[i] = &novel
		}
	}
	g := versions{&generator{snap: &snap, defs: shared[0].defs}}
	if _, err := g.generate("DimmableLight"); err == nil || !strings.Contains(err.Error(), `"novel"`) {
		t.Errorf("generate with classification novel: %v, want a refusal naming it", err)
	}
	o, err := shared.generate("DimmableLight")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(o.Source), "Classification: schema.DeviceClassSimple,") {
		t.Error("DimmableLight's classification is not stated as schema.DeviceClassSimple")
	}
}

// TestBodyRefusesAConditionWithoutConstant: a declared condition is
// stated as the schema.Condition constant
// script/generate_matter_schema.go wrote for it; one schema has no
// constant for stops the generation rather than leaving a name the
// generated file would not compile with.
func TestBodyRefusesAConditionWithoutConstant(t *testing.T) {
	t.Parallel()
	shared := testGenerator(t)
	snap := *shared[0].snap
	snap.DeviceTypes = slices.Clone(shared[0].snap.DeviceTypes)
	for i, dt := range snap.DeviceTypes {
		if dt.Name == "DimmableLight" {
			novel := *dt
			novel.Effective.Conditions = append(slices.Clone(dt.Effective.Conditions), "NoSuchCondition")
			snap.DeviceTypes[i] = &novel
		}
	}
	g := versions{&generator{snap: &snap, defs: shared[0].defs}}
	if _, err := g.generate("DimmableLight"); err == nil || !strings.Contains(err.Error(), "NoSuchCondition") {
		t.Errorf("generate with condition NoSuchCondition: %v, want a refusal naming it", err)
	}
}
