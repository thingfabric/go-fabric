// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
)

// authorityProbe is a dispatcher whose one command answers with what
// AuthorityAt says about Administer on (0, 0x0065).
type authorityProbe struct {
	testCapabilities

	granted map[datatype.Privilege]bool // privilege → CheckACL grants
}

// Version implements [im.Dispatcher].
func (*authorityProbe) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *authorityProbe) Read(context.Context, contract.Subject, ConcreteAttributePath) []ReadResult {
	return nil
}

func (d *authorityProbe) Write(context.Context, contract.Subject, ConcreteAttributePath, AttributeValue) []WriteResult {
	return nil
}

func (d *authorityProbe) Invoke(ctx context.Context, subject contract.Subject, p ConcreteCommandPath, _ any) InvokeResult {
	return InvokeResult{Path: p, Status: AuthorityAt(ctx, 0, 0x0065, 5)}
}

// authorityProbeACL wraps the probe so it implements ACLChecker.
type authorityProbeACL struct {
	*authorityProbe
}

// Version implements [im.Dispatcher].
func (authorityProbeACL) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d authorityProbeACL) CheckACL(_ context.Context, subject contract.Subject, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, privilege datatype.Privilege) contract.Status {
	fabric, node := subject.Fabric, subject.NodeID
	if fabric != 3 || node != 0x77 || endpoint != 0 || cluster != 0x0065 || !d.granted[privilege] {
		return contract.StatusUnsupportedAccess
	}
	return contract.StatusSuccess
}

// probeInvoke invokes Groupcast command 0x02, which is not fabric-scoped,
// so the probe measures AuthorityAt alone — a fabric-scoped command would
// stop at the accessing-fabric gate first (TestFabricScopedInvokeNeedsAFabric).
func probeInvoke(ctx context.Context, d Dispatcher) contract.Status {
	resp := HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), InvokeRequest{Invokes: []CommandInvocation{{
		Path: ConcreteCommandPath{Endpoint: 0, Cluster: 0x0065, Command: 0x02},
	}}})
	return resp.Responses[0].Status.Status
}

// TestFabricScopedInvokeNeedsAFabric pins matter.js's check of
// limits.fabricScoped (CommandInvokeResponse.ts:293-296 at 2fc8945be): a
// fabric-scoped command (GroupKeyManagement KeySetRead, "F A") on a session
// without an accessing fabric answers UnsupportedAccess and never reaches
// the server; the same command with a fabric, and a non-fabric-scoped
// command without one, are dispatched.
func TestFabricScopedInvokeNeedsAFabric(t *testing.T) {
	t.Parallel()
	invoke := func(ctx context.Context, cluster datatype.ClusterID, command datatype.CommandID) contract.Status {
		d := &authorityProbe{}
		resp := HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), InvokeRequest{Invokes: []CommandInvocation{{
			Path: ConcreteCommandPath{Endpoint: 0, Cluster: cluster, Command: command},
		}}})
		return resp.Responses[0].Status.Status
	}
	noFabric := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	if got := invoke(noFabric, 0x003F, 0x01); got != contract.StatusUnsupportedAccess {
		t.Errorf("KeySetRead without a fabric: %v, want UnsupportedAccess", got)
	}
	if got := invoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 2}), 0x003F, 0x01); got == contract.StatusUnsupportedAccess {
		t.Errorf("KeySetRead with a fabric was refused")
	}
	if got := invoke(noFabric, 0x0030, 0x00); got == contract.StatusUnsupportedAccess {
		t.Errorf("ArmFailSafe (not fabric-scoped) without a fabric was refused")
	}
}

// TestAuthorityAtParityMatterJS pins the in-handler access check a command
// consults for a privilege beyond its own (matter.js session.authorityAt,
// as GroupcastServer #requireAdmin uses it): the CASE subject holds what
// the ACL grants, PASE the implicit Administer, and nothing holds anything
// without an ACL source or outside a command.
func TestAuthorityAtParityMatterJS(t *testing.T) {
	t.Parallel()
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3, NodeID: 0x77})

	probe := &authorityProbe{granted: map[datatype.Privilege]bool{3: true, 5: true}}
	if got := probeInvoke(caseCtx, authorityProbeACL{probe}); got != contract.StatusSuccess {
		t.Errorf("CASE subject the ACL grants Administer: %v", got)
	}
	probe.granted[5] = false
	if got := probeInvoke(caseCtx, authorityProbeACL{probe}); got != contract.StatusUnsupportedAccess {
		t.Errorf("CASE subject without Administer: %v", got)
	}
	if got := probeInvoke(contract.WithSubject(caseCtx, func() contract.Subject {
		s := contract.SubjectOf(caseCtx)
		s.AuthMode = datatype.AuthModePASE
		return s
	}()), authorityProbeACL{probe}); got != contract.StatusSuccess {
		t.Errorf("PASE: %v, want the implicit Administer", got)
	}
	// PASE before AddNOC — fabric 0 with the PASE auth mode — holds the
	// implicit Administer, with and without an ACL source.
	preAddNOC := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	if got := probeInvoke(preAddNOC, &authorityProbe{}); got != contract.StatusSuccess {
		t.Errorf("pre-AddNOC PASE without an ACL source: %v, want the implicit Administer", got)
	}
	if got := probeInvoke(preAddNOC, authorityProbeACL{probe}); got != contract.StatusSuccess {
		t.Errorf("pre-AddNOC PASE: %v, want the implicit Administer", got)
	}
	// Fabric 0 without PASE is no grant: the implicit Administer is keyed
	// on the auth mode alone (matter.js
	// packages/protocol/src/interaction/FabricAccessControl.ts:189-191 at
	// 2fc8945be), as on the read, subscribe and dispatcher gates.
	noFabric := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE})
	if got := probeInvoke(noFabric, &authorityProbe{}); got != contract.StatusUnsupportedAccess {
		t.Errorf("fabric 0 without PASE and without an ACL source: %v, want a denial", got)
	}
	if got := probeInvoke(noFabric, authorityProbeACL{probe}); got != contract.StatusUnsupportedAccess {
		t.Errorf("fabric 0 without PASE: %v, want a denial", got)
	}
	if got := probeInvoke(caseCtx, &authorityProbe{}); got != contract.StatusUnsupportedAccess {
		t.Errorf("no ACL source: %v, want a denial", got)
	}
	if got := AuthorityAt(context.Background(), 0, 0x0065, 1); got != contract.StatusUnsupportedAccess {
		t.Errorf("outside a command: %v, want a denial", got)
	}
	stamped := WithAuthority(context.Background(), func(datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
		return contract.StatusBusy
	})
	if got := AuthorityAt(stamped, 0, 0, 0); got != contract.StatusBusy {
		t.Errorf("stamped check: %v", got)
	}
}

// TestGroupInvokeReport pins what a group invoke reports for Groupcast
// testing: nothing for a request that ends before dispatch, the requested
// path when nothing ran, and each endpoint the command ran on.
func TestGroupInvokeReport(t *testing.T) {
	t.Parallel()
	toggle := wildcardInvoke(6, 2)
	concrete := toggle
	concrete.Path = WildcardCommandPath{Cluster: 6, Command: 2}.At(2)

	d := &groupFakeDispatcher{deny: map[uint16]bool{3: true}}
	r := HandleGroupInvoke(groupCtx(2, 3), d, contract.SubjectOf(groupCtx(2, 3)), InvokeRequest{Invokes: []CommandInvocation{toggle}})
	if !r.Processed || len(r.Requested) != 1 || len(r.Dispatched) != 1 || r.Status != contract.StatusSuccess {
		t.Errorf("one member granted, one denied: %+v", r)
	}
	r = HandleGroupInvoke(groupCtx(), d, contract.SubjectOf(groupCtx()), InvokeRequest{Invokes: []CommandInvocation{toggle}})
	if !r.Processed || len(r.Dispatched) != 0 || len(r.Requested) != 1 {
		t.Errorf("no member endpoints: %+v", r)
	}
	for name, req := range map[string]InvokeRequest{
		"timed":    {TimedRequest: true, Invokes: []CommandInvocation{toggle}},
		"concrete": {Invokes: []CommandInvocation{concrete}},
		"two":      {Invokes: []CommandInvocation{toggle, toggle}},
	} {
		if r := HandleGroupInvoke(groupCtx(2), d, contract.SubjectOf(groupCtx(2)), req); r.Processed || r.Status.IsSuccess() {
			t.Errorf("%s: %+v, want an unprocessed failure", name, r)
		}
	}
	// Fields that do not decode: the command fails on each endpoint access
	// control lets it reach (2, not the denied 3) with the decode status,
	// and runs nowhere. matter.js authorises each target before
	// #invokeCommand decodes the fields
	// (packages/protocol/src/action/server/CommandInvokeResponse.ts:384-401,
	// :490-493 at 2fc8945be).
	bad := toggle
	bad.DecodeStatus = contract.StatusConstraintError
	invokedBefore := len(d.invoked)
	r = HandleGroupInvoke(groupCtx(2, 3), d, contract.SubjectOf(groupCtx(2, 3)), InvokeRequest{Invokes: []CommandInvocation{bad}})
	if !r.Processed || r.Status != contract.StatusConstraintError || len(r.Dispatched) != 1 ||
		r.Dispatched[0].Path.Endpoint != 2 || r.Dispatched[0].Status != contract.StatusConstraintError {
		t.Errorf("rejected fields: %+v", r)
	}
	if len(d.invoked) != invokedBefore {
		t.Errorf("a command whose fields did not decode ran on %v", d.invoked[invokedBefore:])
	}
}

// TestGroupcastEventsAreAdministerAndFabricSensitive: GroupcastTesting
// carries access "S A" (groupcast.element.ts).
func TestGroupcastEventsAreAdministerAndFabricSensitive(t *testing.T) {
	t.Parallel()
	if s := eventScope(versiontest.Profile(), 0x0065, 0x00, contract.EventAccess{}); s.ReadPrivilege != 5 || !s.Sensitive {
		t.Error("Groupcast events are not gated like AccessControl's")
	}
	// CommissionerControl's CommissioningRequestResult is "S M"
	// (commissioner-control.element.ts:28): fabric-sensitive, Manage.
	if s := eventScope(versiontest.Profile(), 0x0751, 0x00, contract.EventAccess{}); s.ReadPrivilege != 4 || !s.Sensitive {
		t.Error("CommissionerControl's event is not fabric-sensitive at Manage")
	}
	if s := eventScope(versiontest.Profile(), 0x0006, 0x00, contract.EventAccess{}); s.ReadPrivilege != 1 || s.Sensitive {
		t.Error("an ordinary cluster's events are gated")
	}
	// An event the model does not hold takes its cluster's scope.
	if s := eventScope(versiontest.Profile(), 0x001F, 0x7F, contract.EventAccess{}); s.ReadPrivilege != 5 || !s.Sensitive {
		t.Error("an unknown AccessControl event is not gated as the cluster's")
	}
}
