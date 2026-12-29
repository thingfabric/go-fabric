// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package wire

import (
	"encoding/json"
	"testing"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/internal/versiontest"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/datatype"
	matterparity "thingfabric.dev/go-fabric/parity"
)

// The cases compare the cluster revisions of the generated definitions
// with the embedded matter.js extract (parity/schema.json), so a stale
// revision does not pass review.

type matterCluster struct {
	ID       uint32 `json:"id"`
	Name     string `json:"name"`
	Revision uint16 `json:"revision"`
}

type matterSchema struct {
	Clusters []matterCluster `json:"clusters"`
}

func loadMatterSchemaT(t *testing.T) *matterSchema {
	t.Helper()
	var s matterSchema
	if err := json.Unmarshal(matterparity.SchemaJSON(), &s); err != nil {
		t.Fatalf("unmarshal embedded parity/schema.json: %v", err)
	}
	return &s
}

func clusterByID(s *matterSchema, id uint32) (matterCluster, bool) {
	for _, c := range s.Clusters {
		if c.ID == id {
			return c, true
		}
	}
	return matterCluster{}, false
}

// TestParityMatterJS_WireClusterRevisions holds the revisions of the
// AdministratorCommissioning and ScenesManagement definitions to the ones
// of the embedded matter.js extract. Both servers are cluster/core's.
//
// Cluster 0x0024 (Schedules) is not in the list: matter.js does not define
// it (TestParityMatterJS_SchedulesClusterIsNotShipped).
func TestParityMatterJS_WireClusterRevisions(t *testing.T) {
	t.Parallel()
	schema := loadMatterSchemaT(t)
	cases := []struct {
		id           uint32
		name         string
		codeRevision uint16
	}{
		{uint32(admdef.ClusterID), "AdministratorCommissioning", admdef.Definition(versiontest.Profile()).Revision},
		// ScenesManagement (0x0062) is mandatory on the lights, the plug-in
		// units and the mounted load controls: matter.js's requirement
		// ScenesManagement "M", on-off-light.element.ts:42 and its like in
		// the other device types
		{uint32(scenesdef.ClusterID), "ScenesManagement", scenesdef.Definition(versiontest.Profile()).Revision},
	}
	for _, c := range cases {
		js, ok := clusterByID(schema, c.id)
		if !ok {
			t.Errorf("matter.js schema has no cluster 0x%04X (%s)", c.id, c.name)
			continue
		}
		t.Run(js.Name, func(t *testing.T) {
			t.Parallel()
			if c.codeRevision != js.Revision {
				t.Errorf("code revision %d != matter.js %d for %s (0x%04X)",
					c.codeRevision, js.Revision, js.Name, js.ID)
			}
		})
	}
}

// TestParityMatterJS_SchedulesClusterIsNotShipped: matter.js defines no
// cluster 0x0024 (the draft Schedules cluster), and Apple Home rejects an
// endpoint that advertises it (docs/matter-ecosystem-observations.md). The
// test fails once the extract carries a cluster with that id, so that
// serving it can be judged again.
func TestParityMatterJS_SchedulesClusterIsNotShipped(t *testing.T) {
	t.Parallel()
	schema := loadMatterSchemaT(t)
	// schedulesClusterID is the id of the draft Schedules cluster.
	const schedulesClusterID datatype.ClusterID = 0x0024
	if _, ok := clusterByID(schema, uint32(schedulesClusterID)); ok {
		t.Errorf("matter.js HEAD now defines a cluster at 0x%04X — a Schedules server may be served again; update this test",
			schedulesClusterID)
	}
}
