// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package schema_test

import (
	"encoding/json"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/parity"
)

// TestTimedInvokeMatchesSnapshot holds the generated timed pin against the
// model it is generated from: IsTimedInvoke answers true for exactly the
// request commands whose effective access in parity/schema.json carries
// "timed", across every cluster of the snapshot. A stale timed_gen.go (the
// generator skipped after a snapshot refresh) fails here.
func TestTimedInvokeMatchesSnapshot(t *testing.T) {
	t.Parallel()
	var snap struct {
		Clusters []struct {
			ID       uint32 `json:"id"`
			Name     string `json:"name"`
			Commands []struct {
				ID        uint32 `json:"id"`
				Name      string `json:"name"`
				Direction string `json:"direction"`
				Effective *struct {
					Direction string `json:"direction"`
					Access    struct {
						Timed bool `json:"timed"`
					} `json:"access"`
				} `json:"effective"`
			} `json:"commands"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &snap); err != nil {
		t.Fatalf("parse snapshot: %v", err)
	}
	total := 0
	for _, c := range snap.Clusters {
		want := map[uint32]string{}
		for _, m := range c.Commands {
			// The effective direction, as the generator selects request
			// commands (commandDirection): a derived cluster's override
			// states none of its own.
			dir := m.Direction
			if m.Effective != nil && m.Effective.Direction != "" {
				dir = m.Effective.Direction
			}
			if dir != "request" {
				continue
			}
			if m.Effective == nil {
				t.Fatalf("%s.%s: request command without an effective block", c.Name, m.Name)
			}
			if m.Effective.Access.Timed {
				want[m.ID] = m.Name
			}
		}
		total += len(want)
		for id := range uint32(0x100) {
			name, wantTimed := want[id]
			if got := versiontest.Profile().IsTimedInvoke(datatype.ClusterID(c.ID), datatype.CommandID(id)); got != wantTimed {
				t.Errorf("%s (0x%04X) command 0x%02X %s: IsTimedInvoke = %v, snapshot timed = %v", c.Name, c.ID, id, name, got, wantTimed)
			}
		}
	}
	if total == 0 {
		t.Fatal("snapshot carries no timed request command: the extractor lost access.timed")
	}
}

// TestTimedWriteMatchesSnapshot holds IsTimedWrite against the snapshot:
// true for exactly the attributes whose effective access carries "timed"
// (`effectiveAccess.timed`, matter.js Write.ts:202), across every cluster.
// None does at the pin, so this also fails when the extractor starts
// recording one and timed_gen.go was not regenerated.
func TestTimedWriteMatchesSnapshot(t *testing.T) {
	t.Parallel()
	var snap struct {
		Clusters []struct {
			ID         uint32 `json:"id"`
			Name       string `json:"name"`
			Attributes []struct {
				ID        uint32 `json:"id"`
				Name      string `json:"name"`
				Effective *struct {
					Access struct {
						Timed bool `json:"timed"`
					} `json:"access"`
				} `json:"effective"`
			} `json:"attributes"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &snap); err != nil {
		t.Fatalf("parse snapshot: %v", err)
	}
	for _, c := range snap.Clusters {
		want := map[uint32]bool{}
		for _, a := range c.Attributes {
			if a.Effective != nil && a.Effective.Access.Timed {
				want[a.ID] = true
			}
		}
		for _, a := range c.Attributes {
			if got := versiontest.Profile().IsTimedWrite(datatype.ClusterID(c.ID), datatype.AttributeID(a.ID)); got != want[a.ID] {
				t.Errorf("%s (0x%04X) attribute 0x%04X %s: IsTimedWrite = %v, snapshot timed = %v", c.Name, c.ID, a.ID, a.Name, got, want[a.ID])
			}
		}
	}
}
