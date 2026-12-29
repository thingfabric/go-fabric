// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package im

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/parity"
)

// fabricScopedRecorder serves every attribute on endpoint 0 — or answers
// every path with missing, when set — and records the writes that reach it.
type fabricScopedRecorder struct {
	testCapabilities

	missing contract.Status
	version uint32
	written []ConcreteAttributePath
}

// Version implements [im.Dispatcher].
func (*fabricScopedRecorder) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *fabricScopedRecorder) Read(_ context.Context, subject contract.Subject, p ConcreteAttributePath) []ReadResult {
	return []ReadResult{{Path: p, Status: d.missing}}
}

func (d *fabricScopedRecorder) Write(_ context.Context, subject contract.Subject, p ConcreteAttributePath, _ AttributeValue) []WriteResult {
	if d.missing != contract.StatusSuccess {
		return []WriteResult{{Path: p, Status: d.missing}}
	}
	d.written = append(d.written, p)
	return []WriteResult{{Path: p, Status: contract.StatusSuccess}}
}

// WriteAuthorized expands a wildcard-endpoint path to endpoint 0 and skips
// a location authorize denies, as endpoint.TopologyDispatcher does.
func (d *fabricScopedRecorder) WriteAuthorized(ctx context.Context, subject contract.Subject, p ConcreteAttributePath, v AttributeValue, authorize WriteAuthorizer) []WriteResult {
	if p.HasEndpoint {
		return d.Write(ctx, subject, p, v)
	}
	if authorize != nil && authorize(0, p.Cluster, p.Attribute) != contract.StatusSuccess {
		return nil
	}
	p.Endpoint, p.HasEndpoint = 0, true
	return d.Write(ctx, subject, p, v)
}

// CheckACL grants: the test is about the fabric scope, the gate after
// the access check (a dispatcher without a checker denies).
func (*fabricScopedRecorder) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusSuccess
}

func (d *fabricScopedRecorder) Invoke(context.Context, contract.Subject, ConcreteCommandPath, any) InvokeResult {
	return InvokeResult{}
}

func (d *fabricScopedRecorder) CurrentDataVersion(context.Context, datatype.EndpointNumber, datatype.ClusterID) (datatype.DataVersion, bool) {
	return datatype.DataVersion(d.version), d.version != 0
}

var (
	_ Dispatcher        = (*fabricScopedRecorder)(nil)
	_ AuthorizingWriter = (*fabricScopedRecorder)(nil)
	_ DataVersionReader = (*fabricScopedRecorder)(nil)
)

// fabricScopedWritableOfSnapshot is every attribute of parity/schema.json with
// a writable access that has an "F" or an "S" — matter.js's
// limits.fabricScoped on a writable attribute, read from the snapshot itself
// rather than from the generated table the gate uses.
func fabricScopedWritableOfSnapshot(t *testing.T) []ConcreteAttributePath {
	t.Helper()
	var snap struct {
		Clusters []struct {
			ID         uint32 `json:"id"`
			Attributes []struct {
				ID        uint32 `json:"id"`
				Effective *struct {
					Access struct {
						RW     string `json:"rw"`
						Fabric string `json:"fabric"`
					} `json:"access"`
				} `json:"effective"`
			} `json:"attributes"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &snap); err != nil {
		t.Fatalf("parse snapshot: %v", err)
	}
	var out []ConcreteAttributePath
	for _, c := range snap.Clusters {
		for _, a := range c.Attributes {
			if a.Effective == nil {
				t.Fatalf("cluster 0x%04X attribute 0x%04X: the snapshot carries no effective layer", c.ID, a.ID)
			}
			acc := a.Effective.Access
			if acc.RW == "" || acc.RW == "R" || (acc.Fabric != "F" && acc.Fabric != "S") {
				continue
			}
			out = append(out, ConcreteAttributePath{Cluster: datatype.ClusterID(c.ID), Attribute: datatype.AttributeID(a.ID), HasEndpoint: true, HasCluster: true, HasAttribute: true})
		}
	}
	if len(out) == 0 {
		t.Fatal("the snapshot names no writable fabric-scoped attribute: the test checks nothing")
	}
	return out
}

func fabricScopedCtx(fabricIndex datatype.FabricIndex, pase bool) context.Context {
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex})
	if pase {
		ctx = contract.WithSubject(ctx, func() contract.Subject { s := contract.SubjectOf(ctx); s.AuthMode = datatype.AuthModePASE; return s }())
	}
	return contract.WithSubject(ctx, func() contract.Subject { s := contract.SubjectOf(ctx); s.Timed = false; return s }())
}

// TestWriteFabricScopedAttributeNeedsAccessingFabric: a write to a
// fabric-scoped attribute on a session with no accessing fabric answers
// UNSUPPORTED_ACCESS before a cluster server sees it, for every writable
// fabric-scoped attribute of the snapshot. Mirrors matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts:255-258 at
// 2fc8945be (`limits.fabricScoped && !this.session.fabric` →
// Status.UnsupportedAccess); chip src/app/WriteHandler.cpp:803-811 at
// 043d5633 answers the same status for a fabric-scoped list. A PASE session
// before AddNOC has no fabric (matter.js RemoteActorContext.ts:211,
// `fabric?.fabricIndex ?? FabricIndex.NO_FABRIC`; chip
// SecureSession.cpp:175-177); after AddNOC it carries the new one
// (matter.js `if (session.isPase)`, `session.fabric = fabric`,
// packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:281-284; chip
// OperationalCredentialsCluster.cpp:543-546 AdoptFabricIndex) and writes.
func TestWriteFabricScopedAttributeNeedsAccessingFabric(t *testing.T) {
	t.Parallel()
	sessions := []struct {
		name        string
		fabricIndex datatype.FabricIndex
		pase        bool
		want        contract.Status
	}{
		{"PASE before AddNOC", 0, true, contract.StatusUnsupportedAccess},
		{"no fabric and not PASE", 0, false, contract.StatusUnsupportedAccess},
		{"a fabric the bridge could not resolve, PASE", 255, true, contract.StatusUnsupportedAccess},
		{"PASE after AddNOC", 1, true, contract.StatusSuccess},
		{"CASE on a fabric", 1, false, contract.StatusSuccess},
		{"CASE on the last fabric index", 254, false, contract.StatusSuccess},
	}
	for _, p := range fabricScopedWritableOfSnapshot(t) {
		for _, s := range sessions {
			t.Run(fmt.Sprintf("0x%04X/0x%04X/%s", p.Cluster, p.Attribute, s.name), func(t *testing.T) {
				t.Parallel()
				d := &fabricScopedRecorder{}
				resp := HandleWrite(fabricScopedCtx(s.fabricIndex, s.pase), d, contract.SubjectOf(fabricScopedCtx(s.fabricIndex, s.pase)), WriteRequest{Writes: []AttributeWrite{{Path: p}}}).Response
				if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != s.want {
					t.Fatalf("responses = %+v, want one %v", resp.Responses, s.want)
				}
				if wrote := len(d.written) == 1; wrote != (s.want == contract.StatusSuccess) {
					t.Fatalf("the write reached the dispatcher: %v (written %v), want %v", wrote, d.written, s.want == contract.StatusSuccess)
				}
			})
		}
	}
}

// TestWriteFabricScopedGateOrder: the statuses matter.js answers before the
// accessing-fabric check stay the answer (AttributeWriteResponse.ts:228-258
// at 2fc8945be: existence, writable, write privilege, timed, then the
// fabric; the cases here take existence), and the check comes before the
// DataVersion (:261-264).
func TestWriteFabricScopedGateOrder(t *testing.T) {
	t.Parallel()
	acl := ConcreteAttributePath{Cluster: 0x001F, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	pase := fabricScopedCtx(0, true)

	t.Run("a path that does not exist keeps its own status", func(t *testing.T) {
		t.Parallel()
		for _, missing := range []contract.Status{contract.StatusUnsupportedEndpoint, contract.StatusUnsupportedCluster, contract.StatusUnsupportedAttribute} {
			d := &fabricScopedRecorder{missing: missing}
			resp := HandleWrite(pase, d, contract.SubjectOf(pase), WriteRequest{Writes: []AttributeWrite{{Path: acl}}}).Response
			if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != missing {
				t.Fatalf("responses = %+v, want one %v", resp.Responses, missing)
			}
		}
	})

	t.Run("the accessing fabric is judged before the DataVersion", func(t *testing.T) {
		t.Parallel()
		d := &fabricScopedRecorder{version: 7}
		resp := HandleWrite(pase, d, contract.SubjectOf(pase), WriteRequest{Writes: []AttributeWrite{{Path: acl, DataVersion: 3, HasDataVersion: true}}}).Response
		if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != contract.StatusUnsupportedAccess {
			t.Fatalf("responses = %+v, want one UnsupportedAccess", resp.Responses)
		}
	})

	t.Run("a wildcard-endpoint write skips the attribute", func(t *testing.T) {
		t.Parallel()
		d := &fabricScopedRecorder{}
		wild := acl
		wild.HasEndpoint = false
		resp := HandleWrite(pase, d, contract.SubjectOf(pase), WriteRequest{Writes: []AttributeWrite{{Path: wild}}}).Response
		if len(resp.Responses) != 0 || len(d.written) != 0 {
			t.Fatalf("responses = %+v, written = %v, want neither", resp.Responses, d.written)
		}
	})

	t.Run("an attribute that is not fabric-scoped is written over PASE before AddNOC", func(t *testing.T) {
		t.Parallel()
		d := &fabricScopedRecorder{}
		breadcrumb := ConcreteAttributePath{Cluster: 0x0030, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		wild := breadcrumb
		wild.HasEndpoint = false
		resp := HandleWrite(pase, d, contract.SubjectOf(pase), WriteRequest{Writes: []AttributeWrite{{Path: breadcrumb}, {Path: wild}}}).Response
		if len(resp.Responses) != 2 || resp.Responses[0].Status.Status != contract.StatusSuccess || resp.Responses[1].Status.Status != contract.StatusSuccess {
			t.Fatalf("responses = %+v, want two Success", resp.Responses)
		}
		if len(d.written) != 2 {
			t.Fatalf("written = %v, want both", d.written)
		}
	})
}
