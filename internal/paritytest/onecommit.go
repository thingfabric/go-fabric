// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// OneCommitSetter is a cluster server a host sets attributes of
// (specserver.AttributeSetter), that tells its change listeners of them
// ([contract.AttributeChangeNotifier]) and describes itself
// ([contract.ClusterServer]'s MatterDescribe, which names the definition
// the quieter attributes are read from).
type OneCommitSetter interface {
	MatterDescribe() contract.ClusterDescription
	MatterRead(ctx context.Context, attrID datatype.AttributeID) (value any, ok bool)
	SetAttributes(ctx context.Context, patch specserver.Patch) error
	OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func())
}

// SetIsOneCommit is a guard: one host set is one commit. It sets values —
// one attribute or more — on srv in one SetAttributes and fails tb unless
// srv is of type name (as %T prints it), the set is accepted, every
// attribute of values reads differently after it than before (the premise:
// the set changes each of them), and
//
//   - the change listeners heard exactly one [contract.Change], naming
//     every attribute of values — the bridge advances a cluster's
//     DataVersion once per Change, so one Change is one advance, as
//     matter.js advances a datasource's version once per commit that
//     changed a value;
//   - when srv has report listeners ([contract.AttributeReportNotifier]),
//     none heard a report before the change, no attribute was reported
//     twice, and at most one report named an attribute that is not
//     quieter ("Q"): the set's own report. A quieter attribute's report is
//     its throttle's, one each when it lets the change out at once; which
//     attributes are quieter is read from the cluster's registered
//     definition ([spec.Lookup] of the description's ID), and a second report
//     the definition cannot classify fails as not measurable;
//   - the change states the values it was from and to ([contract.Change].Values):
//     for every attribute of values an entry whose New a local actor reads
//     while the listener runs and whose Old is what it read before the set,
//     but for the attributes notStated lists;
//   - when srv keeps a data version of its own (MatterDataVersion), the
//     set advanced it at most once.
//
// The coverage test in this package holds every SetAttributes of a
// cluster server under cluster/ to a call of this function naming its
// type, or to an entry that says why the measurement is not performable.
func SetIsOneCommit(tb testing.TB, name string, srv OneCommitSetter, values map[datatype.AttributeID]any) {
	tb.Helper()
	if got := fmt.Sprintf("%T", srv); got != name {
		tb.Fatalf("SetIsOneCommit: the server is %s, the call names %s", got, name)
	}
	if len(values) == 0 {
		tb.Fatalf("%s: SetIsOneCommit needs a set of one attribute or more", name)
	}
	ids := slices.Sorted(maps.Keys(values))
	before, had := map[datatype.AttributeID]any{}, map[datatype.AttributeID]bool{}
	for _, id := range ids {
		before[id], had[id] = srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
	}
	versioned, ownVersion := srv.(contract.ClusterDataVersion)
	var v0 datatype.DataVersion
	if ownVersion {
		v0 = versioned.MatterDataVersion()
	}
	var (
		mu      sync.Mutex
		changes []contract.Change
		reports []contract.Change
		early   bool // a report came before the first change
	)
	unsubscribe := srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
		checkStated(ctx, tb, name, srv, c, before, had)
		mu.Lock()
		changes = append(changes, c)
		mu.Unlock()
	})
	unreport := func() {}
	if rn, ok := srv.(contract.AttributeReportNotifier); ok {
		unreport = rn.OnAttributeReport(func(_ context.Context, c contract.Change) {
			mu.Lock()
			if len(changes) == 0 {
				early = true
			}
			reports = append(reports, c)
			mu.Unlock()
		})
	}
	err := srv.SetAttributes(context.Background(), specbase.Values(values))
	unsubscribe()
	unreport()
	defer func() {
		if len(changes) == 1 { // measured
			setsFormAChain(tb, name, srv, values, before)
		}
	}()
	mu.Lock()
	defer mu.Unlock()
	if err != nil {
		tb.Fatalf("%s: SetAttributes(%v): %v", name, values, err)
	}
	for _, id := range ids {
		if after, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); reflect.DeepEqual(after, before[id]) {
			tb.Fatalf("%s: attribute 0x%04X reads %v before and after the set: the set does not change it", name, id, after)
		}
	}
	if len(changes) != 1 {
		tb.Fatalf("%s: one SetAttributes of %04X fired OnAttributeChange %d times (%v), want 1", name, ids, len(changes), changes)
	}
	for _, id := range ids {
		if !slices.Contains(changes[0].Attributes, id) {
			tb.Errorf("%s: the one Change %v does not name attribute 0x%04X", name, changes[0].Attributes, id)
		}
	}
	checkReports(tb, name, srv, reports, early)
	if ownVersion {
		if d := versioned.MatterDataVersion() - v0; d > 1 {
			tb.Errorf("%s: one SetAttributes advanced the server's own data version %d times, want at most 1", name, d)
		}
	}
}

// checkReports holds the report listeners' calls of one set to
// [SetIsOneCommit]'s rule.
func checkReports(tb testing.TB, name string, srv OneCommitSetter, reports []contract.Change, early bool) {
	tb.Helper()
	if early {
		tb.Errorf("%s: a report listener was told before the change listeners", name)
	}
	seen := map[datatype.AttributeID]bool{}
	for _, r := range reports {
		for _, id := range r.Attributes {
			if seen[id] {
				tb.Errorf("%s: attribute 0x%04X reported twice by one SetAttributes (%v)", name, id, reports)
			}
			seen[id] = true
		}
	}
	if len(reports) < 2 {
		return
	}
	def := spec.DefinitionsOf(versiontest.Profile()).Cluster(srv.MatterDescribe().ID)
	if def == nil {
		tb.Errorf("%s: %d reports for one SetAttributes (%v) and no registered definition to tell the quieter attributes: not measurable", name, len(reports), reports)
		return
	}
	plain := 0
	for _, r := range reports {
		if slices.ContainsFunc(r.Attributes, func(id datatype.AttributeID) bool {
			a := def.Attribute(id)
			return a == nil || !a.Quality.Quieter
		}) {
			plain++
		}
	}
	if plain > 1 {
		tb.Errorf("%s: one SetAttributes told the report listeners %d reports of attributes that are not quieter (%v), want 1", name, plain, reports)
	}
}
