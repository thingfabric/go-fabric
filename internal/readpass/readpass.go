// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package readpass is what one read — a ReadRequest, a subscription's
// priming report, one of its later reports — remembers while it walks the
// node: the accessing fabric's access-control entries and the privileges
// they grant its subject at each location. The access check asks the entry
// source once, however many locations and paths the read resolves to.
//
// A read that goes out in chunks renews its pass before it generates the
// next one ([Pass.Renew]), so a change of the ACL takes effect at the chunk
// after it, however long the peer takes to answer the one before.
//
// Writes and commands have no pass: each access check of theirs reads the
// entries, as an earlier part of the same request may have changed them.
package readpass

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/aclrule"
)

// Pass is the access-control view of one read's subject. A nil Pass
// remembers nothing. It is safe for concurrent use.
type Pass struct {
	subject contract.Subject
	view    atomic.Pointer[View]
}

type passKey struct{}

// ModuleRequestKey marks passKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (passKey) ModuleRequestKey() {}

// Begin returns ctx with a pass for subject, and the pass: the one ctx
// carries for that subject, else a new one.
func Begin(ctx context.Context, subject contract.Subject) (context.Context, *Pass) {
	if p := Of(ctx, subject); p != nil {
		return ctx, p
	}
	p := &Pass{subject: subject}
	p.Renew()
	return context.WithValue(ctx, passKey{}, p), p
}

// Of returns the pass ctx carries for subject, nil when there is none: what
// was judged for one subject answers for no other.
func Of(ctx context.Context, subject contract.Subject) *Pass {
	p, _ := ctx.Value(passKey{}).(*Pass)
	if p == nil || p.subject.AuthMode != subject.AuthMode || p.subject.Fabric != subject.Fabric ||
		p.subject.NodeID != subject.NodeID || !slices.Equal(p.subject.CATs, subject.CATs) {
		return nil
	}
	return p
}

// Renew forgets the entries and the grants: the next check reads the
// entries again.
func (p *Pass) Renew() {
	if p != nil {
		p.view.Store(&View{granted: map[location]aclrule.Privileges{}})
	}
}

// View is the pass as it stands: one check takes it once, so its entries
// and its grants belong together also while the pass is renewed.
func (p *Pass) View() *View {
	if p == nil {
		return nil
	}
	return p.view.Load()
}

type location struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
}

// View is the entries of one listing and what they grant. A nil View
// remembers nothing.
type View struct {
	mu      sync.Mutex
	listed  bool
	entries []contract.ACLEntry
	err     error
	granted map[location]aclrule.Privileges
}

// Entries returns the entries list returns, asking it once. An error is
// remembered too: entries that cannot be read grant nothing until the pass
// is renewed.
func (v *View) Entries(list func() ([]contract.ACLEntry, error)) ([]contract.ACLEntry, error) {
	if v == nil {
		return list()
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.listed {
		v.entries, v.err = list()
		v.listed = true
	}
	return v.entries, v.err
}

// Granted returns the privileges judge finds at (endpoint, cluster), asking
// it once per location.
func (v *View) Granted(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, judge func() aclrule.Privileges) aclrule.Privileges {
	if v == nil {
		return judge()
	}
	at := location{endpoint, cluster}
	v.mu.Lock()
	granted, known := v.granted[at]
	v.mu.Unlock()
	if known {
		return granted
	}
	granted = judge()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.granted[at] = granted
	return granted
}

type heldKey struct{}

// ModuleRequestKey marks heldKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (heldKey) ModuleRequestKey() {}

// HeldFunc reports whether the reader holds (endpoint, cluster) at version
// already, by the DataVersionFilters of its request.
type HeldFunc func(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, version datatype.DataVersion) bool

// WithHeld has the reads under ctx leave out the values of the clusters the
// reader holds: their results carry the version and no value, and the
// reader's filter drops them. A nil held ends it for the reads under ctx.
func WithHeld(ctx context.Context, held HeldFunc) context.Context {
	return context.WithValue(ctx, heldKey{}, held)
}

// Held asks the function [WithHeld] stamped on ctx; false without one.
func Held(ctx context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, version datatype.DataVersion) bool {
	held, _ := ctx.Value(heldKey{}).(HeldFunc)
	return held != nil && held(endpoint, cluster, version)
}
