// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/internal/metriclabel"
	"thingfabric.dev/go-fabric/node"
)

// Metrics is a recording metrics port (node.Metrics) for a test: a device
// of the site reports to it when its Topology.Configure sets
// cfg.Metrics. It keeps every name per attribute set (keyed by the set's
// canonical form, "key=value" joined by commas) and every call whose keys
// are not its name's (contract.MetricAttributeKeys, [Metrics.CheckAttributeKeys]).
// Safe for concurrent use.
type Metrics struct {
	// mu guards counters, gauges and bad.
	mu       sync.Mutex
	counters map[string]map[string]int64
	gauges   map[string]map[string]int64
	bad      []error
}

var _ node.Metrics = (*Metrics)(nil)

// NewMetrics returns an empty recording port.
func NewMetrics() *Metrics {
	return &Metrics{counters: map[string]map[string]int64{}, gauges: map[string]map[string]int64{}}
}

// record keeps value under name's set attrs in into, adding or setting.
func (m *Metrics) record(into map[string]map[string]int64, name string, value int64, add bool, attrs []slog.Attr) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := metriclabel.Check(name, attrs); err != nil {
		m.bad = append(m.bad, err)
	}
	sets := into[name]
	if sets == nil {
		sets = map[string]int64{}
		into[name] = sets
	}
	k := metriclabel.Key(attrs)
	if add {
		sets[k] += value
	} else {
		sets[k] = value
	}
}

// Counter implements node.Metrics. ctx is not read: the recorder keeps
// the numbers only.
func (m *Metrics) Counter(_ context.Context, name string, delta int64, attrs ...slog.Attr) {
	m.record(m.counters, name, delta, true, attrs)
}

// Gauge implements node.Metrics. ctx is not read.
func (m *Metrics) Gauge(_ context.Context, name string, value int64, attrs ...slog.Attr) {
	m.record(m.gauges, name, value, false, attrs)
}

// Count returns the sum of the deltas counter name received, over every
// attribute set.
func (m *Metrics) Count(name string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, v := range m.counters[name] {
		n += v
	}
	return n
}

// CountOf returns the sum of the deltas counter name received with the
// attribute set attrs.
func (m *Metrics) CountOf(name string, attrs ...slog.Attr) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.counters[name][metriclabel.Key(attrs)]
}

// GaugeValue returns the sum of the last levels gauge name was set to,
// over its attribute sets, and whether it was set at all.
func (m *Metrics) GaugeValue(name string) (int64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sets, ok := m.gauges[name]
	var n int64
	for _, v := range sets {
		n += v
	}
	return n, ok
}

// GaugeOf returns the last level gauge name was set to for the attribute
// set attrs, and whether that set was set at all.
func (m *Metrics) GaugeOf(name string, attrs ...slog.Attr) (int64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.gauges[name][metriclabel.Key(attrs)]
	return v, ok
}

// GaugeSets returns gauge name's last level per attribute set, keyed by
// the set's canonical form; the map is the caller's.
func (m *Metrics) GaugeSets(name string) map[string]int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]int64, len(m.gauges[name]))
	for k, v := range m.gauges[name] {
		out[k] = v
	}
	return out
}

// CheckAttributeKeys returns an error naming every call so far whose
// attribute keys were not exactly its name's, in their order
// (contract.MetricAttributeKeys); nil when every call matched.
func (m *Metrics) CheckAttributeKeys() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return errors.Join(m.bad...)
}
