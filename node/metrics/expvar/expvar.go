// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package expvarmetrics implements the node's metrics port
// ([contract.Metrics], node.Config.Metrics) on the standard library's
// expvar, so a daemon that serves net/http's /debug/vars (expvar's
// handler) shows the named set without code of its own and without a
// dependency beyond the standard library (ADR 0025 principle 12).
//
// Each name is an [expvar.Int] published under prefix + name. A name that
// carries attributes (contract.MetricAttributeKeys) keeps that total and
// adds an [expvar.Map] under prefix + name + [BySuffix], one entry per
// attribute set, keyed by the set's canonical form — "key=value" in the
// order the call carries them, joined by commas:
//
//	"fabric.im.received": 12,
//	"fabric.im.received.by": {"matter.fabric_index=1,matter.session_type=case": 12}
//
// A counter's total is the sum of its deltas; a gauge's total is the sum
// of the current levels of its sets, which the adapter keeps. A name
// called without attributes is only the Int, as before labels existed.
//
// The named set (contract.MetricNames) is published at zero by [New] —
// the Map of a name with attributes empty — so a dashboard sees every
// name before its first event; a name outside the set is published on its
// first use.
package expvarmetrics

import (
	"context"
	"expvar"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/metriclabel"
)

// BySuffix is the suffix of the [expvar.Map] that holds a name's levels
// per attribute set, beside the name's total.
const BySuffix = ".by"

// Metrics publishes the node's counters and gauges on expvar. It is safe
// for concurrent use.
type Metrics struct{ s *published }

// published is the variable set of one prefix. expvar's names are
// process-wide, so every [New] of a prefix shares one: one lock orders
// every update of a name's total and its per-set map, whichever Metrics
// made it, and a total is always the sum of its map.
type published struct {
	prefix string
	// mu guards vars and maps and orders every update of their values.
	mu   sync.Mutex
	vars map[string]*expvar.Int
	maps map[string]*expvar.Map
}

// prefixes holds the [published] set of each prefix of the process.
var prefixes sync.Map // string → *published

var _ contract.Metrics = (*Metrics)(nil)

// New returns the port publishing under prefix ("fabric." gives
// "fabric.sessions.open"). expvar's names are process-wide: a second New
// with the same prefix shares the first one's variables rather than
// panicking on the duplicate.
func New(prefix string) *Metrics {
	fresh := &published{prefix: prefix, vars: map[string]*expvar.Int{}, maps: map[string]*expvar.Map{}}
	s := fresh
	if v, loaded := prefixes.LoadOrStore(prefix, fresh); loaded {
		s, _ = v.(*published) // the register holds only *published
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range contract.MetricNames() {
		s.intVarLocked(name)
		if contract.MetricAttributeKeys(name) != nil {
			s.mapVarLocked(name)
		}
	}
	return &Metrics{s: s}
}

// Counter implements [contract.Metrics]: adds delta to prefix + name and,
// for a call with attributes, to the set's entry of prefix + name +
// [BySuffix], both under one lock, so the total is the sum of the map.
// ctx is not read: expvar keeps no exemplar.
func (m *Metrics) Counter(_ context.Context, name string, delta int64, attrs ...slog.Attr) {
	s := m.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.intVarLocked(name).Add(delta)
	if len(attrs) > 0 {
		s.mapVarLocked(name).Add(metriclabel.Key(attrs), delta)
	}
}

// Gauge implements [contract.Metrics]: sets prefix + name to value; for a
// call with attributes, sets the set's entry of prefix + name +
// [BySuffix] to value and prefix + name to the sum of the entries. ctx is
// not read.
func (m *Metrics) Gauge(_ context.Context, name string, value int64, attrs ...slog.Attr) {
	s := m.s
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.intVarLocked(name)
	if len(attrs) == 0 {
		total.Set(value)
		return
	}
	by := s.mapVarLocked(name)
	key := metriclabel.Key(attrs)
	level, ok := by.Get(key).(*expvar.Int)
	if !ok {
		level = new(expvar.Int)
		by.Set(key, level)
	}
	level.Set(value)
	var sum int64
	by.Do(func(kv expvar.KeyValue) {
		if v, ok := kv.Value.(*expvar.Int); ok {
			sum += v.Value()
		}
	})
	total.Set(sum)
}

// Value returns the current value of name — what /debug/vars shows for
// prefix + name: a counter's total, a gauge's level or, with attributes,
// the sum of its sets' levels.
func (m *Metrics) Value(name string) int64 {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	return m.s.intVarLocked(name).Value()
}

// ValueOf returns the current value of name's attribute set attrs — the
// entry /debug/vars shows under prefix + name + [BySuffix]; 0 for a set
// never reported.
func (m *Metrics) ValueOf(name string, attrs ...slog.Attr) int64 {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	if v, ok := m.s.mapVarLocked(name).Get(metriclabel.Key(attrs)).(*expvar.Int); ok {
		return v.Value()
	}
	return 0
}

// intVarLocked returns the variable of name, publishing it on first use.
// A variable of the same full name published another way is shared; one
// of another type under that name is shadowed by a private variable,
// since expvar cannot publish twice.
func (s *published) intVarLocked(name string) *expvar.Int {
	if v, ok := s.vars[name]; ok {
		return v
	}
	full := s.prefix + name
	var v *expvar.Int
	switch existing := expvar.Get(full).(type) {
	case nil:
		v = expvar.NewInt(full)
	case *expvar.Int:
		v = existing
	default:
		v = new(expvar.Int)
	}
	s.vars[name] = v
	return v
}

// mapVarLocked returns the per-set map of name, publishing it on first
// use, shared or shadowed as [published.intVarLocked].
func (s *published) mapVarLocked(name string) *expvar.Map {
	if v, ok := s.maps[name]; ok {
		return v
	}
	full := s.prefix + name + BySuffix
	var v *expvar.Map
	switch existing := expvar.Get(full).(type) {
	case nil:
		v = expvar.NewMap(full)
	case *expvar.Map:
		v = existing
	default:
		v = new(expvar.Map).Init()
	}
	s.maps[name] = v
	return v
}
