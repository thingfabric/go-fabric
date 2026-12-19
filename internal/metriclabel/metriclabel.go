// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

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

// load returns the set p holds, building it with build on first use.
func load(p *atomic.Pointer[[]slog.Attr], build func() []slog.Attr) []slog.Attr {
	if s := p.Load(); s != nil {
		return *s
	}
	s := build()
	p.CompareAndSwap(nil, &s)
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
// contract.MetricAttributeKeys gives. The empty set's key is "".
func Key(attrs []slog.Attr) string {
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
// (contract.MetricAttributeKeys), in their order; nil when it does.
func Check(name string, attrs []slog.Attr) error {
	want := contract.MetricAttributeKeys(name)
	ok := len(attrs) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = attrs[i].Key == want[i]
	}
	if ok {
		return nil
	}
	got := make([]string, len(attrs))
	for i, a := range attrs {
		got[i] = a.Key
	}
	return fmt.Errorf("metric %s carries the keys %v, want %v", name, got, want)
}

// Level is one attribute set's level of a gauge.
type Level struct {
	Attrs []slog.Attr
	Value int64
}

// Gauge is the bookkeeping of one gauge kept per attribute set: the sets
// it reported, so a set that empties is reported at 0 once. Safe for
// concurrent use; the levels of one Set call reach the port before those
// of the next, so the port's last level of every set is the newest
// snapshot's.
type Gauge struct {
	mu sync.Mutex
	// reported are the sets reported at a level other than 0, by key.
	reported map[string][]slog.Attr
}

// Set reports levels to m under name — each set at its level — and every
// set reported before and absent from levels at 0. read is called under
// the gauge's lock and returns the snapshot, so a slower caller cannot
// report an older snapshot after a newer one; it must not call back into
// the gauge. A nil m reports nothing and keeps the record.
func (g *Gauge) Set(ctx context.Context, m contract.Metrics, name string, read func() []Level) {
	if m == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	levels := read()
	seen := make(map[string]bool, len(levels))
	next := make(map[string][]slog.Attr, len(levels))
	for _, l := range levels {
		k := Key(l.Attrs)
		seen[k] = true
		m.Gauge(ctx, name, l.Value, l.Attrs...)
		if l.Value != 0 {
			next[k] = l.Attrs
		}
	}
	for k, attrs := range g.reported {
		if !seen[k] {
			m.Gauge(ctx, name, 0, attrs...)
		}
	}
	g.reported = next
}

// Zero reports every set reported before at 0 and forgets them: the
// gauge of a stack that stopped.
func (g *Gauge) Zero(ctx context.Context, m contract.Metrics, name string) {
	g.Set(ctx, m, name, func() []Level { return nil })
}
