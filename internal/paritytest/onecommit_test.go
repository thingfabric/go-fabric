// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	_ "thingfabric.dev/go-fabric/cluster/spec/levelcontrol" // registers the LevelControl definition
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// fakeSetter is a server whose SetAttributes stores the values and tells
// its listeners fires times, each change naming names (every set id when
// nil); fail refuses the set, still leaves the value as it was.
type fakeSetter struct {
	values  map[datatype.AttributeID]any
	fires   int
	names   []datatype.AttributeID
	fail    error
	still   bool
	mu      sync.Mutex
	listens []func(context.Context, contract.Change)
}

func (f *fakeSetter) MatterRead(ctx context.Context, id datatype.AttributeID) (any, bool) {
	v, ok := f.values[id]
	return v, ok
}

func (f *fakeSetter) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	if f.fail != nil {
		return f.fail
	}
	var ids []datatype.AttributeID
	for id, v := range values {
		if !f.still {
			f.values[id] = v
		}
		ids = append(ids, id)
	}
	if f.names != nil {
		ids = f.names
	}
	for range f.fires {
		f.mu.Lock()
		ls := append([]func(context.Context, contract.Change){}, f.listens...)
		f.mu.Unlock()
		for _, l := range ls {
			l(ctx, contract.Change{Attributes: ids})
		}
	}
	return nil
}

// MatterDescribe names no registered cluster: two reports of one set are
// not measurable against a definition.
func (f *fakeSetter) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{}
}

func (f *fakeSetter) OnAttributeChange(cb func(context.Context, contract.Change)) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listens = append(f.listens, cb)
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.listens = nil
	}
}

// recTB records a helper's failures; a Fatalf ends the goroutine as
// testing's does.
type recTB struct {
	testing.TB
	mu   sync.Mutex
	msgs []string
}

func (r *recTB) Helper() {}

func (r *recTB) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
}

func (r *recTB) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

// run calls SetIsOneCommit on its own goroutine and returns what it
// reported.
func run(name string, srv paritytest.OneCommitSetter, values map[datatype.AttributeID]any) []string {
	r := &recTB{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		paritytest.SetIsOneCommit(r, name, srv, values)
	}()
	<-done
	return r.msgs
}

// TestSetIsOneCommit: the guard passes a set told as one change of its
// attributes and fails each other case with its reason.
func TestSetIsOneCommit(t *testing.T) {
	t.Parallel()
	fresh := func(mod func(*fakeSetter)) *fakeSetter {
		f := &fakeSetter{values: map[datatype.AttributeID]any{1: 1, 2: 2}, fires: 1}
		if mod != nil {
			mod(f)
		}
		return f
	}
	two := map[datatype.AttributeID]any{1: 10, 2: 20}
	for _, c := range []struct {
		name   string
		typ    string
		srv    *fakeSetter
		values map[datatype.AttributeID]any
		want   string // "" passes
	}{
		{"one change", "*paritytest_test.fakeSetter", fresh(nil), two, ""},
		{"wrong type name", "*x.Y", fresh(nil), two, "the call names"},
		{"one attribute", "*paritytest_test.fakeSetter", fresh(nil), map[datatype.AttributeID]any{1: 10}, ""},
		{"no attribute", "*paritytest_test.fakeSetter", fresh(nil), map[datatype.AttributeID]any{}, "one attribute or more"},
		{"refused", "*paritytest_test.fakeSetter", fresh(func(f *fakeSetter) { f.fail = errors.New("no") }), two, "SetAttributes"},
		{"no change", "*paritytest_test.fakeSetter", fresh(func(f *fakeSetter) { f.still = true }), two, "does not change it"},
		{"two changes", "*paritytest_test.fakeSetter", fresh(func(f *fakeSetter) { f.fires = 2 }), two, "fired OnAttributeChange 2 times"},
		{"a change short of an attribute", "*paritytest_test.fakeSetter", fresh(func(f *fakeSetter) { f.names = []datatype.AttributeID{1} }), two, "does not name attribute 0x0002"},
	} {
		msgs := run(c.typ, c.srv, c.values)
		switch {
		case c.want == "" && len(msgs) != 0:
			t.Errorf("%s: failed with %v", c.name, msgs)
		case c.want != "" && (len(msgs) == 0 || !strings.Contains(strings.Join(msgs, "\n"), c.want)):
			t.Errorf("%s: reported %v, want %q", c.name, msgs, c.want)
		}
	}
}

// reportSetter is a fakeSetter with report listeners, a cluster id and a
// data version of its own: SetAttributes tells the change listeners once,
// then the report listeners each of reports, and advances the version
// bumps times. early reports before the change.
type reportSetter struct {
	fakeSetter
	cluster datatype.ClusterID
	reports [][]datatype.AttributeID
	early   bool
	bumps   uint32
	version uint32
	rmu     sync.Mutex
	rls     []func(context.Context, contract.Change)
}

// MatterDescribe implements [contract.ClusterServer].
func (r *reportSetter) MatterDescribe() contract.ClusterDescription {
	d := contract.ClusterDescription{}
	d.ID = r.cluster
	return d
}

func (r *reportSetter) MatterDataVersion() datatype.DataVersion {
	return datatype.DataVersion(r.version)
}

func (r *reportSetter) OnAttributeReport(cb func(context.Context, contract.Change)) func() {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	r.rls = append(r.rls, cb)
	return func() {}
}

func (r *reportSetter) report(ctx context.Context) {
	r.rmu.Lock()
	ls := slices.Clone(r.rls)
	r.rmu.Unlock()
	for _, ids := range r.reports {
		for _, l := range ls {
			l(ctx, contract.Change{Attributes: ids})
		}
	}
}

func (r *reportSetter) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	r.version += r.bumps
	if r.early {
		r.report(ctx)
	}
	if err := r.fakeSetter.SetAttributes(ctx, specbase.Values(values)); err != nil {
		return err
	}
	if !r.early {
		r.report(ctx)
	}
	return nil
}

// TestSetIsOneCommitReports: the guard holds the report listeners and the
// server's own data version to one commit. LevelControl (0x0008) is the
// registered definition: CurrentLevel (0x0000) is quieter, OnLevel
// (0x0011) is not.
func TestSetIsOneCommitReports(t *testing.T) {
	t.Parallel()
	const typ = "*paritytest_test.reportSetter"
	fresh := func(mod func(*reportSetter)) *reportSetter {
		r := &reportSetter{fakeSetter: fakeSetter{values: map[datatype.AttributeID]any{0x0000: 1, 0x0011: 2}, fires: 1}, cluster: 0x0008, bumps: 1}
		r.reports = [][]datatype.AttributeID{{0x0011}, {0x0000}}
		if mod != nil {
			mod(r)
		}
		return r
	}
	set := map[datatype.AttributeID]any{0x0000: 10, 0x0011: 20}
	for _, c := range []struct {
		name string
		srv  *reportSetter
		want string // "" passes
	}{
		{"the set's report and a quieter's", fresh(nil), ""},
		{"one report", fresh(func(r *reportSetter) { r.reports = [][]datatype.AttributeID{{0x0000, 0x0011}} }), ""},
		{"two plain reports", fresh(func(r *reportSetter) { r.reports = [][]datatype.AttributeID{{0x0011}, {0x0011, 0x0000}} }), "not quieter"},
		{"an attribute reported twice", fresh(func(r *reportSetter) { r.reports = [][]datatype.AttributeID{{0x0000}, {0x0000}} }), "reported twice"},
		{"a report before the change", fresh(func(r *reportSetter) { r.early = true }), "before the change"},
		{"two reports and no definition", fresh(func(r *reportSetter) { r.cluster = 0xFFF1 }), "not measurable"},
		{"two advances", fresh(func(r *reportSetter) { r.bumps = 2 }), "data version 2 times"},
	} {
		msgs := run(typ, c.srv, set)
		switch {
		case c.want == "" && len(msgs) != 0:
			t.Errorf("%s: failed with %v", c.name, msgs)
		case c.want != "" && (len(msgs) == 0 || !strings.Contains(strings.Join(msgs, "\n"), c.want)):
			t.Errorf("%s: reported %v, want %q", c.name, msgs, c.want)
		}
	}
}
