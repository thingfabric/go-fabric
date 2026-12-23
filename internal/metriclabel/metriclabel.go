// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package metriclabel holds the module's side of the metric attributes
// (contract.MetricAttributeKeys, concept v17): the precomputed attribute
// sets the record sites pass to a contract.Metrics, the bookkeeping of a
// gauge kept per attribute set, the canonical key of a set and the check
// that a call carries exactly its name's keys.
package metriclabel

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// SessionType is a session's type as a metric names it
// (contract.TraceSessionType, the contract.MetricSession… values).
type SessionType uint8

// The session types; the zero value is Unknown.
const (
	Unknown SessionType = iota
	Unsecured
	PASE
	CASE
	Group
	sessionTypes
)

// String is the type's attribute value.
func (t SessionType) String() string {
	switch t {
	case Unsecured:
		return contract.MetricSessionUnsecured
	case PASE:
		return contract.MetricSessionPASE
	case CASE:
		return contract.MetricSessionCASE
	case Group:
		return contract.MetricSessionGroup
	default:
		return contract.MetricSessionUnknown
	}
}

// OfAuthMode is the type of a secure session authenticated by m; Unknown
// for a mode that names no session (none, internal).
func OfAuthMode(m datatype.AuthMode) SessionType {
	switch m {
	case datatype.AuthModePASE:
		return PASE
	case datatype.AuthModeCASE:
		return CASE
	case datatype.AuthModeGroup:
		return Group
	default:
		return Unknown
	}
}

// OfSession is the type of a session the client stack holds
// (client/exchange.Session's IsSecure and AuthMode): Unsecured for the
// unsecured session a handshake runs on, the type of its auth mode for a
// secure one ([OfAuthMode]). The package takes the two answers, not the
// session: the bridge reaches no client machinery (ADR 0032).
func OfSession(secure bool, mode datatype.AuthMode) SessionType {
	if !secure {
		return Unsecured
	}
	return OfAuthMode(mode)
}

// The precomputed attribute sets, built on first use and never modified:
// a record site passes one without allocating (the port must not retain
// or modify it, contract.Metrics).
var (
	fabricSession [256 * int(sessionTypes)]atomic.Pointer[[]slog.Attr]
	fabricOnly    [256]atomic.Pointer[[]slog.Attr]
	sessionOnly   [sessionTypes]atomic.Pointer[[]slog.Attr]
)

// precomputedKey is the canonical key of a precomputed set, by the
// address of its first attribute ([Key]).
type precomputedKey struct {
	n   int
	key string
}

// keys maps the first attribute of every precomputed set to the set's
// canonical key: [Key] answers a precomputed set without building the
// string. The sets are never freed, so an address is never reused.
var keys sync.Map // *slog.Attr → precomputedKey

// load returns the set p holds, building it with build on first use and
// registering its canonical key.
func load(p *atomic.Pointer[[]slog.Attr], build func() []slog.Attr) []slog.Attr {
	if s := p.Load(); s != nil {
		return *s
	}
	s := build()
	if p.CompareAndSwap(nil, &s) {
		keys.Store(&s[0], precomputedKey{n: len(s), key: buildKey(s)})
	}
	return *p.Load()
}

// FabricSession is the set (fabric index, session type) — the keys of
// sessions.open, im.received and im.sent.
func FabricSession(fabric datatype.FabricIndex, t SessionType) []slog.Attr {
	if t >= sessionTypes {
		t = Unknown
	}
	return load(&fabricSession[int(fabric)*int(sessionTypes)+int(t)], func() []slog.Attr {
		return []slog.Attr{
			slog.Int(contract.TraceFabricIndex, int(fabric)),
			slog.String(contract.TraceSessionType, t.String()),
		}
	})
}

// Fabric is the set (fabric index) — the key of subscriptions.active.
func Fabric(fabric datatype.FabricIndex) []slog.Attr {
	return load(&fabricOnly[fabric], func() []slog.Attr {
		return []slog.Attr{slog.Int(contract.TraceFabricIndex, int(fabric))}
	})
}

// Session is the set (session type) — the key of mrp.retransmits.
func Session(t SessionType) []slog.Attr {
	if t >= sessionTypes {
		t = Unknown
	}
	return load(&sessionOnly[t], func() []slog.Attr {
		return []slog.Attr{slog.String(contract.TraceSessionType, t.String())}
	})
}

// Key is the canonical key of an attribute set: "key=value" joined by
// commas, in the order the set carries them — the order
// contract.MetricAttributeKeys gives. The empty set's key is "". A set
// this package precomputed ([FabricSession], [Fabric], [Session]) is
// answered from its registered key, without allocating; any other set is
// built.
func Key(attrs []slog.Attr) string {
	if len(attrs) > 0 {
		if v, ok := keys.Load(&attrs[0]); ok {
			if pk, isKey := v.(precomputedKey); isKey && pk.n == len(attrs) {
				return pk.key
			}
		}
	}
	return buildKey(attrs)
}

// buildKey builds the canonical key of attrs ([Key]).
func buildKey(attrs []slog.Attr) string {
	switch len(attrs) {
	case 0:
		return ""
	case 1:
		return attrs[0].Key + "=" + attrs[0].Value.String()
	}
	var b strings.Builder
	for i, a := range attrs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(a.Key)
		b.WriteByte('=')
		b.WriteString(a.Value.String())
	}
	return b.String()
}

// Check reports whether attrs carries exactly the keys of name
// (contract.MetricAttributeKeys), in their order, each with the value the
// contract states: [contract.TraceFabricIndex] an slog.Int (KindInt64) of
// 0 to 254, [contract.TraceSessionType] an slog.String naming one of the
// contract.MetricSession… values. nil when it does.
func Check(name string, attrs []slog.Attr) error {
	want := contract.MetricAttributeKeys(name)
	ok := len(attrs) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = attrs[i].Key == want[i]
	}
	if !ok {
		got := make([]string, len(attrs))
		for i, a := range attrs {
			got[i] = a.Key
		}
		return fmt.Errorf("metric %s carries the keys %v, want %v", name, got, want)
	}
	for _, a := range attrs {
		if err := checkValue(a); err != nil {
			return fmt.Errorf("metric %s: %w", name, err)
		}
	}
	return nil
}

// checkValue reports whether a's value is of the kind and range its key
// promises ([Check]).
func checkValue(a slog.Attr) error {
	v := a.Value
	switch a.Key {
	case contract.TraceFabricIndex:
		if v.Kind() != slog.KindInt64 {
			return fmt.Errorf("%s is a %s, want an Int", a.Key, v.Kind())
		}
		if f := v.Int64(); f < 0 || f > 254 {
			return fmt.Errorf("%s = %d, outside 0 to 254", a.Key, f)
		}
	case contract.TraceSessionType:
		if v.Kind() != slog.KindString {
			return fmt.Errorf("%s is a %s, want a String", a.Key, v.Kind())
		}
		switch v.String() {
		case contract.MetricSessionPASE, contract.MetricSessionCASE, contract.MetricSessionGroup,
			contract.MetricSessionUnsecured, contract.MetricSessionUnknown:
		default:
			return fmt.Errorf("%s = %q, not a contract.MetricSession… value", a.Key, v.String())
		}
	}
	return nil
}

// Level is one attribute set's level of a gauge.
type Level struct {
	Attrs []slog.Attr
	Value int64
}

// Port is an attached metrics port as a [Gauge] knows it: its identity
// is the pointer, so a gauge tells a port swapped in from the one that
// received its sets without comparing the host's implementations (which
// need not be comparable).
type Port struct{ M contract.Metrics }

// PortOf is m as a [Port], nil for a nil m (no port records nothing).
func PortOf(m contract.Metrics) *Port {
	if m == nil {
		return nil
	}
	return &Port{M: m}
}

// Gauge is the bookkeeping of one gauge kept per attribute set: the port
// that received its sets and the sets it reported there, so a set that
// empties is reported at 0 once. Safe for concurrent use; the levels of
// one Set call reach the port before those of the next, so the port's
// last level of every set is the newest snapshot's.
type Gauge struct {
	mu sync.Mutex
	// port received the sets in reported; nil before the first Set and
	// after Zero.
	port *Port
	// reported are the sets reported to port at a level other than 0, by
	// key.
	reported map[string][]slog.Attr
}

// Set reports levels to p under name — each set at its level — and every
// set reported before and absent from levels at 0. A gauge whose sets
// went to another port first reports them there at 0 (a port swapped
// mid-run is left at 0, not at its last levels). read is called under the
// gauge's lock and returns the snapshot, so a slower caller cannot report
// an older snapshot after a newer one; it must not call back into the
// gauge. A nil p, or one without a port, reports nothing.
func (g *Gauge) Set(ctx context.Context, p *Port, name string, read func() []Level) {
	if p == nil || p.M == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.port != p {
		g.zeroLocked(ctx, name)
		g.port = p
	}
	levels := read()
	seen := make(map[string]bool, len(levels))
	next := make(map[string][]slog.Attr, len(levels))
	for _, l := range levels {
		k := Key(l.Attrs)
		seen[k] = true
		p.M.Gauge(ctx, name, l.Value, l.Attrs...)
		if l.Value != 0 {
			next[k] = l.Attrs
		}
	}
	for k, attrs := range g.reported {
		if !seen[k] {
			p.M.Gauge(ctx, name, 0, attrs...)
		}
	}
	g.reported = next
}

// Zero reports every set still up at 0 to the port that received it and
// forgets the port: the gauge of a stack that stopped, or of a port
// detached or swapped.
func (g *Gauge) Zero(ctx context.Context, name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.zeroLocked(ctx, name)
}

// zeroLocked is [Gauge.Zero] with g.mu held.
func (g *Gauge) zeroLocked(ctx context.Context, name string) {
	if g.port != nil && g.port.M != nil {
		for _, attrs := range g.reported {
			g.port.M.Gauge(ctx, name, 0, attrs...)
		}
	}
	g.port, g.reported = nil, nil
}
