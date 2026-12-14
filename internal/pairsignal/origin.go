// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package pairsignal

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"time"
)

// Origin is the layer that created an Interaction Model status: the
// number alone does not tell (UNSUPPORTED_ACCESS comes from the access
// check and from a fabric-scoped element without a fabric, BUSY from the
// interaction and from a server, FAILURE and CONSTRAINT_ERROR from the
// validation and from a handler), so the place that creates a status
// marks its origin (notes/reads/2026-12-14-fact-composition-command-report.md
// §B.1, the verdict).
type Origin string

// The origins.
const (
	// OriginACL: the access check refused the subject.
	OriginACL Origin = "acl"
	// OriginPath: the element does not exist or is not writable.
	OriginPath Origin = "path"
	// OriginTimed: a timed-interaction check — the element needs a timed
	// interaction, or the Timed Request before it does not match or
	// expired.
	OriginTimed Origin = "timed"
	// OriginMessage: the interaction's own checks — the request's shape,
	// a fabric-scoped element on a session without a fabric, the Large
	// Message transport, a DataVersion, another write holding the
	// attribute.
	OriginMessage Origin = "message"
	// OriginValidation: the payload against the cluster's definition,
	// before any server ran.
	OriginValidation Origin = "validation"
	// OriginServer: a cluster server of this module answered it with a
	// status of its own.
	OriginServer Origin = "server"
	// OriginHost: the host's answer — a contract.StatusError a host port
	// returned, or an error of no status type, answered FAILURE.
	OriginHost Origin = "host"
)

// Mark is the origin of one element's status and how long its handler
// ran. Element is the command or attribute id.
type Mark struct {
	Endpoint uint16
	Cluster  uint32
	Element  uint32
	Origin   Origin
	// Handler is how long the cluster server's handler (and the host port
	// behind it) ran, 0 when none ran.
	Handler time.Duration
	// HostError is a host's error of no status type, answered FAILURE.
	HostError bool
	// Text is the handler's error text, "" without one.
	Text string
}

// Trace collects the marks of one request. The interaction model and the
// dispatcher mark into the trace the bridge puts into the request's
// context ([WithTrace]); without one, marking does nothing.
type Trace struct {
	now   func() time.Time
	mu    sync.Mutex
	marks []Mark
}

// maxMarks bounds a trace: a request's paths are bounded by the
// interaction's path limit, and a trace beyond it keeps the first.
const maxMarks = 256

type traceKey struct{}

// WithTrace is ctx carrying a new trace whose durations are measured on
// now.
func WithTrace(ctx context.Context, now func() time.Time) (context.Context, *Trace) {
	t := &Trace{now: now}
	return context.WithValue(ctx, traceKey{}, t), t
}

func traceOf(ctx context.Context) *Trace {
	t, _ := ctx.Value(traceKey{}).(*Trace)
	return t
}

// MarkOrigin records origin as the creator of the status of the element
// at (endpoint, cluster, element), when ctx carries a trace.
func MarkOrigin(ctx context.Context, endpoint uint16, cluster, element uint32, origin Origin) {
	if t := traceOf(ctx); t != nil {
		t.update(endpoint, cluster, element, func(m *Mark) { m.Origin = origin })
	}
}

// MarkHandlerError records a handler's error: its origin (host or
// server), whether it was a host's error of no status type, and its text.
func MarkHandlerError(ctx context.Context, endpoint uint16, cluster, element uint32, origin Origin, hostError bool, text string) {
	if t := traceOf(ctx); t != nil {
		t.update(endpoint, cluster, element, func(m *Mark) { m.Origin, m.HostError, m.Text = origin, hostError, text })
	}
}

// BeginHandler starts timing the handler of the element; the returned
// function stops it. Without a trace it is a no-op.
func BeginHandler(ctx context.Context, endpoint uint16, cluster, element uint32) (done func()) {
	t := traceOf(ctx)
	if t == nil || t.now == nil {
		return func() {}
	}
	start := t.now()
	return func() {
		d := t.now().Sub(start)
		t.update(endpoint, cluster, element, func(m *Mark) { m.Handler += d })
	}
}

func (t *Trace) update(endpoint uint16, cluster, element uint32, fn func(*Mark)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.marks {
		if m := &t.marks[i]; m.Endpoint == endpoint && m.Cluster == cluster && m.Element == element {
			fn(m)
			return
		}
	}
	if len(t.marks) >= maxMarks {
		return
	}
	m := Mark{Endpoint: endpoint, Cluster: cluster, Element: element}
	fn(&m)
	t.marks = append(t.marks, m)
}

// Of is the mark of the element, false for one nothing marked.
func (t *Trace) Of(endpoint uint16, cluster, element uint32) (Mark, bool) {
	if t == nil {
		return Mark{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, m := range t.marks {
		if m.Endpoint == endpoint && m.Cluster == cluster && m.Element == element {
			return m, true
		}
	}
	return Mark{}, false
}

// Canon renders a scalar attribute value for comparison: a bool, a
// number or a string as fmt's %v, a pointer by what it points at, a nil
// pointer and a null Nullable (a struct of Value and Null) as "null".
// ok is false for any other value — a list or a struct is not compared.
func Canon(v any) (s string, ok bool) {
	rv := reflect.ValueOf(v)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return "null", true
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return "null", true
	}
	switch rv.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64, reflect.String:
		return fmt.Sprintf("%v", rv.Interface()), true
	case reflect.Struct:
		t := rv.Type()
		if t.NumField() == 2 && t.Field(0).Name == "Value" && t.Field(1).Name == "Null" && t.Field(1).Type.Kind() == reflect.Bool {
			if rv.Field(1).Bool() {
				return "null", true
			}
			return Canon(rv.Field(0).Interface())
		}
	default:
	}
	return "", false
}
