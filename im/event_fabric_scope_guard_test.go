// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"encoding/json"
	"testing"

	"thingfabric.dev/go-fabric/parity"
)

// TestEveryFabricScopedEventIsFabricSensitive guards the
// rule the model's events fall under. An event whose payload carries a FabricIndex
// (field 254) is fabric-scoped; matter.js filters a fabric-scoped event
// that is not fabric-sensitive too when the read asks for fabric
// filtering (packages/protocol/src/action/server/EventReadResponse.ts:353-364
// at 2fc8945be), as AuthorizeEventReports does with a record that names its
// fabric. At the pinned snapshot every such event is fabric-sensitive; this
// test fails when a snapshot brings one that is not, naming the event — its
// generated payload then has to name its fabric ([contract.FabricEvent]).
func TestEveryFabricScopedEventIsFabricSensitive(t *testing.T) {
	t.Parallel()
	var snap struct {
		Clusters []struct {
			Name   string `json:"name"`
			Events []struct {
				Name      string `json:"name"`
				Effective struct {
					Access struct {
						Fabric string `json:"fabric"`
					} `json:"access"`
					Fields []struct {
						ID uint32 `json:"id"`
					} `json:"fields"`
				} `json:"effective"`
			} `json:"events"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &snap); err != nil {
		t.Fatal(err)
	}
	scoped := 0
	for _, c := range snap.Clusters {
		for _, e := range c.Events {
			hasIndex := false
			for _, f := range e.Effective.Fields {
				if f.ID == 254 {
					hasIndex = true
				}
			}
			if !hasIndex {
				continue
			}
			scoped++
			if e.Effective.Access.Fabric != "S" {
				t.Errorf("%s.%s is fabric-scoped (field 254) but not fabric-sensitive (access fabric %q): see that its payload names its fabric",
					c.Name, e.Name, e.Effective.Access.Fabric)
			}
		}
	}
	if scoped == 0 {
		t.Fatal("no event with a FabricIndex field found — the snapshot's shape moved")
	}
}
