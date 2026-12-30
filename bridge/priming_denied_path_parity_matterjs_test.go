// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// endpointZeroDenied grants the subject everything but endpoint 0, which it
// answers with status.
type endpointZeroDenied struct {
	fakeReadOnlyDispatcher
	status contract.Status
}

// Version implements [im.Dispatcher].
func (*endpointZeroDenied) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *endpointZeroDenied) CheckACL(_ context.Context, subject contract.Subject, ep datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.Privilege) contract.Status {
	if ep == 0 {
		return d.status
	}
	return contract.StatusSuccess
}

func (d *endpointZeroDenied) Read(_ context.Context, subject contract.Subject, p im.ConcreteAttributePath) []im.ReadResult {
	if !p.HasEndpoint {
		p0, p1 := p, p
		p0.Endpoint, p0.HasEndpoint = 0, true
		p1.Endpoint, p1.HasEndpoint = 1, true
		return []im.ReadResult{{Path: p0, Status: contract.StatusSuccess}, {Path: p1, Status: contract.StatusSuccess}}
	}
	return []im.ReadResult{{Path: p, Status: contract.StatusSuccess}}
}

// TestPrimingReportAnswersADeniedConcretePath: a concrete path the subject may not
// read is answered in the priming report with the access check's status, ahead of the
// values, and counts for no existent attribute; a wildcard path leaves the denied
// endpoint out. A re-established subscription reports no status. Mirrors matter.js at
// 2fc8945be: the method addConcrete
// (packages/protocol/src/action/server/AttributeReadResponse.ts:202-310)
// answers a denied concrete path with a status at its View pass and at its
// read-level pass (#authorize, AttributeReadResponse.ts:463-485) and does not
// count it as existent (the getter counts, AttributeReadResponse.ts:125-131);
// the priming report passes the statuses through, held back
// until the first value (packages/node/src/node/server/ServerSubscription.ts:663-691),
// as a Read answers it (im.ReadReports).
func TestPrimingReportAnswersADeniedConcretePath(t *testing.T) {
	t.Parallel()
	denied := accessControlACLPath()
	allowed := im.ConcreteAttributePath{Endpoint: 1, HasEndpoint: true, Cluster: 6, HasCluster: true, Attribute: 0, HasAttribute: true}
	wildcard := im.ConcreteAttributePath{Cluster: 6, HasCluster: true, Attribute: 0, HasAttribute: true}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, FabricFiltered: true})
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}, logger: slog.New(slog.DiscardHandler)}

	for _, status := range []contract.Status{contract.StatusUnsupportedAccess, contract.StatusAccessRestricted} {
		d := &endpointZeroDenied{status: status}
		p := b.newPrimingSource(ctx, d, im.SubscribeRequest{AttributeRequests: []im.ConcreteAttributePath{allowed, denied, wildcard}})
		var got []im.AttributeReport
		for rep, ok := p.next(); ok; rep, ok = p.next() {
			got = append(got, rep)
		}
		if len(got) != 3 || !got[0].IsStatus || got[0].Path != denied || got[0].Status.Status != status ||
			got[1].IsStatus || got[1].Path != allowed || got[2].IsStatus || got[2].Path.Endpoint != 1 {
			t.Fatalf("checker status %v: priming reports %+v, want the status of %+v, then the values at endpoint 1", status, got, denied)
		}
		if p.matched != 2 {
			t.Errorf("checker status %v: %d existent attributes, want 2 (the denied path counts for none)", status, p.matched)
		}

		re := b.newPrimingSource(ctx, d, im.SubscribeRequest{AttributeRequests: []im.ConcreteAttributePath{denied, allowed}})
		re.suppressStatuses = true
		if rep, ok := re.next(); !ok || rep.IsStatus || rep.Path != allowed {
			t.Errorf("checker status %v, statuses suppressed: first report %+v (%t), want the value of %+v", status, rep, ok, allowed)
		}
	}

	// A subscription whose only concrete path is denied matches nothing.
	if b.newPrimingSource(ctx, &endpointZeroDenied{status: contract.StatusUnsupportedAccess}, im.SubscribeRequest{AttributeRequests: []im.ConcreteAttributePath{denied}}).matches() {
		t.Error("a denied concrete path established the subscription")
	}
}

// countingReads is an endpointZeroDenied that counts the dispatcher reads.
type countingReads struct {
	endpointZeroDenied
	reads int
}

// Version implements [im.Dispatcher].
func (*countingReads) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *countingReads) Read(ctx context.Context, subject contract.Subject, p im.ConcreteAttributePath) []im.ReadResult {
	d.reads++
	return d.endpointZeroDenied.Read(ctx, subject, p)
}

// TestPrimingMatchesStopsAtTheFirstMatch: whether a Subscribe matches
// anything (matter.js ServerSubscription.ts:727-731 at 2fc8945be, "no
// attributes or events are matching the query") is decided by reading the
// request's paths in turn up to the first readable attribute; the order the
// priming report gives its statuses plays no part in it.
func TestPrimingMatchesStopsAtTheFirstMatch(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, FabricFiltered: true})
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}, logger: slog.New(slog.DiscardHandler)}
	paths := make([]im.ConcreteAttributePath, 5)
	for i := range paths {
		paths[i] = im.ConcreteAttributePath{Endpoint: 1, HasEndpoint: true, Cluster: 6, HasCluster: true, Attribute: datatype.AttributeID(i), HasAttribute: true}
	}
	d := &countingReads{endpointZeroDenied: endpointZeroDenied{status: contract.StatusUnsupportedAccess}}
	if !b.primingMatches(ctx, d, im.SubscribeRequest{AttributeRequests: paths}) {
		t.Fatal("a readable concrete path did not match")
	}
	if d.reads != 1 {
		t.Errorf("%d dispatcher reads to find the first match, want 1", d.reads)
	}
}
