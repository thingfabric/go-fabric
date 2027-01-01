// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
)

// valueMemory is the last value of attributes of one endpoint, against which a
// change notification is judged: a notifier says that something of its device
// changed, the comparison says what.
//
// An endpoint's plain attributes share one in a wiring
// ([wiredEndpoint.valuesOf]): an endpoint's measurement source and a
// cluster server that forwards its notifier are told of one change twice,
// and the first to read it reports it — one change, one DataVersion
// advance, as one matter.js commit advances a cluster's version once
// (packages/node/src/behavior/state/managed/Datasource.ts:1662-1673 at
// 2fc8945be). A quieter attribute has its own, which outlives the wiring with
// the attribute's throttle ([quietPath]).
//
// The host's servers are read under mu, on purpose: of two notifications that
// overlap, the value read last is then the one remembered last. Read outside, an
// older reading could be stored over a newer one; the memory then held a value
// the device no longer has, and its next change back went unreported. The price
// is a rule for the host, which a server's read keeps anyway: MatterRead calls
// no notifier and waits for none.
type valueMemory struct {
	mu sync.Mutex
	// ep is the endpoint read; nil while the memory is out of a wiring, when it
	// reads nothing.
	ep *endpointpkg.Endpoint
	// last has an entry for every attribute covered.
	last map[im.ConcreteAttributePath]lastValue
	// before are the values an earlier wiring's memory held when it was parked:
	// what an attribute covered now goes on from.
	before map[im.ConcreteAttributePath]lastValue
}

// lastValue is what the last look at an attribute found; answered is false when
// no server had a value.
type lastValue struct {
	value    attributeReading
	answered bool
}

func (v lastValue) null() bool { return !v.answered || v.value.raw == nil }

// valueStep is one look at an attribute: what the memory held and what the
// look found. A value no server answers counts as null.
type valueStep struct {
	path     im.ConcreteAttributePath
	was, now lastValue
}

func (s valueStep) moved() bool {
	if s.was.null() && s.now.null() {
		return false
	}
	return !s.was.answered || !s.now.answered || !s.was.value.equal(s.now.value)
}

func newValueMemory(ep *endpointpkg.Endpoint) *valueMemory {
	return &valueMemory{ep: ep, last: make(map[im.ConcreteAttributePath]lastValue)}
}

// goOnFrom makes the memory cover an attribute prev covers with the value prev
// was parked with, not the one it has now: what changed in between is then found
// by [valueMemory.moved]. A nil prev has none.
func (m *valueMemory) goOnFrom(prev *valueMemory) {
	if prev == nil {
		return
	}
	prev.mu.Lock()
	before := prev.last
	prev.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.before = before
}

// attach makes ep the endpoint read, the same instance in a later topology.
func (m *valueMemory) attach(ep *endpointpkg.Endpoint) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ep = ep
}

// park takes the memory out of its wiring: it reads nothing from then on, so
// what it holds stays the last value told. A nil memory has nothing to park.
func (m *valueMemory) park() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ep = nil
}

// cover makes the memory hold paths, each not covered yet with the value it
// goes on from ([valueMemory.goOnFrom]), or else its value now.
func (m *valueMemory) cover(paths []im.ConcreteAttributePath) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fresh := make([]im.ConcreteAttributePath, 0, len(paths))
	for _, p := range paths {
		if _, covered := m.last[p]; covered {
			continue
		}
		if v, known := m.before[p]; known {
			m.last[p] = v
			continue
		}
		fresh = append(fresh, p)
	}
	m.lookLocked(fresh)
}

// covers reports whether the memory holds an attribute of cluster.
func (m *valueMemory) covers(cluster datatype.ClusterID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for p := range m.last {
		if p.Cluster == cluster {
			return true
		}
	}
	return false
}

// coversPath reports whether the memory holds p.
func (m *valueMemory) coversPath(p im.ConcreteAttributePath) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, covered := m.last[p]
	return covered
}

// changed returns the paths whose value moved since the last look. One no
// server answers is among them on every notification: nothing says that it did
// not move. A parked memory looks at nothing: the next wiring finds the change.
func (m *valueMemory) changed(paths []im.ConcreteAttributePath) []im.ConcreteAttributePath {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ep == nil {
		return nil
	}
	var out []im.ConcreteAttributePath
	seen := m.lookLocked(paths)
	for i := range seen {
		if s := &seen[i]; s.moved() || !s.now.answered {
			out = append(out, s.path)
		}
	}
	return out
}

// moved looks at every attribute covered and returns the paths whose value is
// another than the last one, by cluster and attribute. It is how a wiring finds
// the changes nobody heard, so what the memory went on from is let go. A nil
// memory covers nothing.
func (m *valueMemory) moved() []im.ConcreteAttributePath {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.before = nil
	if m.ep == nil {
		return nil
	}
	paths := slices.SortedFunc(maps.Keys(m.last), func(a, b im.ConcreteAttributePath) int {
		return cmp.Or(cmp.Compare(a.Cluster, b.Cluster), cmp.Compare(a.Attribute, b.Attribute))
	})
	var out []im.ConcreteAttributePath
	seen := m.lookLocked(paths)
	for i := range seen {
		if seen[i].moved() {
			out = append(out, seen[i].path)
		}
	}
	return out
}

// settle takes the current value of p for a change its server reports itself,
// and says whether the memory did not know the change yet. One of an attribute
// it does not cover is always new to it, and stays uncovered.
func (m *valueMemory) settle(p im.ConcreteAttributePath) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, covered := m.last[p]; !covered || m.ep == nil {
		return true
	}
	return m.lookLocked([]im.ConcreteAttributePath{p})[0].moved()
}

// refresh takes the current value of each of paths that is covered, for a change
// that is reported whatever the memory holds: a controller's write made it
// ([Bridge.settleWrite]), or its server told it itself ([toldListener]).
func (m *valueMemory) refresh(paths ...im.ConcreteAttributePath) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ep == nil {
		return
	}
	covered := make([]im.ConcreteAttributePath, 0, len(paths))
	for _, p := range paths {
		if _, ok := m.last[p]; ok {
			covered = append(covered, p)
		}
	}
	m.lookLocked(covered)
}

// follow looks at p and hands a change to told, before the next look: what told
// hears comes in the order of the readings. A memory out of a wiring looks at
// nothing, and the next wiring finds the change.
func (m *valueMemory) follow(p im.ConcreteAttributePath, told func(*endpointpkg.Endpoint, valueStep)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ep == nil {
		return
	}
	if s := m.lookLocked([]im.ConcreteAttributePath{p})[0]; s.moved() {
		told(m.ep, s)
	}
}

// lookLocked reads paths and remembers what it finds: the one place a value
// enters the memory.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func (m *valueMemory) lookLocked(paths []im.ConcreteAttributePath) []valueStep {
	if len(paths) == 0 {
		return nil
	}
	servers := map[datatype.ClusterID]contract.ClusterServer{}
	for _, srv := range endpointpkg.ClusterServers(m.ep) {
		if srv != nil {
			servers[srv.MatterDescribe().ID] = srv
		}
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	steps := make([]valueStep, 0, len(paths))
	for _, p := range paths {
		s := valueStep{path: p, was: m.last[p]}
		if srv := servers[p.Cluster]; srv != nil {
			if v, ok := srv.MatterRead(ctx, p.Attribute); ok {
				s.now = lastValue{value: readingOf(im.AttributeValue{Value: v}), answered: true}
			}
		}
		m.last[p] = s.now
		steps = append(steps, s)
	}
	return steps
}

// versionAdvances is the clusters of an endpoint whose DataVersion one commit
// advanced: each advances once, however many of its attributes moved. The zero
// value has none.
type versionAdvances struct {
	clusters map[datatype.ClusterID]struct{}
}

// advance advances the version of cluster on ep, unless the commit did.
func (a *versionAdvances) advance(ep *endpointpkg.Endpoint, cluster datatype.ClusterID) {
	if a.has(cluster) {
		return
	}
	ep.BumpDataVersionOf(cluster)
	a.note(cluster)
}

// note records an advance made elsewhere.
func (a *versionAdvances) note(cluster datatype.ClusterID) {
	if a.clusters == nil {
		a.clusters = make(map[datatype.ClusterID]struct{}, 1)
	}
	a.clusters[cluster] = struct{}{}
}

func (a *versionAdvances) has(cluster datatype.ClusterID) bool {
	_, done := a.clusters[cluster]
	return done
}
