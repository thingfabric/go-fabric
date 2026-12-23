// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
// ran. Index is the element's place in the request's list (an Invoke's
// command, a Write's data element), Element the command or attribute id:
// two data elements on one attribute — a list replaced and appended to in
// one Write — keep a mark each.
type Mark struct {
	Index    int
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
// context ([WithTrace]); without one, marking does nothing. The
// interaction model names the element it works on ([Enter]) and each
// response entry it appends for it ([Answered]), so a response entry
// finds its element's mark and its place in the request ([Trace.IndexOf]).
type Trace struct {
	now     func() time.Time
	mu      sync.Mutex
	cur     int
	marks   []Mark
	answers []int
	dropped int
	end     Origin
}

// maxMarks bounds a trace's marks and its answered entries: a request's
// paths are bounded by the interaction's path limit, and a trace beyond
// it keeps the first and counts the rest ([Trace.Dropped]).
const maxMarks = 256

type traceKey struct{}

// ModuleRequestKey marks traceKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (traceKey) ModuleRequestKey() {}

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

// Enter names the request element the marks that follow belong to: its
// index in the request's list.
func Enter(ctx context.Context, index int) {
	if t := traceOf(ctx); t != nil {
		t.mu.Lock()
		t.cur = index
		t.mu.Unlock()
	}
}

// Answered records that n response entries were appended for the
// current element, in the response's order.
func Answered(ctx context.Context, n int) {
	t := traceOf(ctx)
	if t == nil || n <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for range n {
		if len(t.answers) >= maxMarks {
			t.dropped++
			continue
		}
		t.answers = append(t.answers, t.cur)
	}
}

// MarkEnd records origin as the creator of the status that ended the
// interaction as a whole (an im.WriteResponse's Status).
func MarkEnd(ctx context.Context, origin Origin) {
	if t := traceOf(ctx); t != nil {
		t.mu.Lock()
		t.end = origin
		t.mu.Unlock()
	}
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
	t.mu.Lock()
	index := t.cur
	t.mu.Unlock()
	start := t.now()
	return func() {
		d := t.now().Sub(start)
		t.updateAt(index, endpoint, cluster, element, func(m *Mark) { m.Handler += d })
	}
}

func (t *Trace) update(endpoint uint16, cluster, element uint32, fn func(*Mark)) {
	t.mu.Lock()
	index := t.cur
	t.mu.Unlock()
	t.updateAt(index, endpoint, cluster, element, fn)
}

func (t *Trace) updateAt(index int, endpoint uint16, cluster, element uint32, fn func(*Mark)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.marks {
		if m := &t.marks[i]; m.Index == index && m.Endpoint == endpoint && m.Cluster == cluster && m.Element == element {
			fn(m)
			return
		}
	}
	if len(t.marks) >= maxMarks {
		t.dropped++
		return
	}
	m := Mark{Index: index, Endpoint: endpoint, Cluster: cluster, Element: element}
	fn(&m)
	t.marks = append(t.marks, m)
}

// Of is the mark of the element at index, false for one nothing marked.
func (t *Trace) Of(index int, endpoint uint16, cluster, element uint32) (Mark, bool) {
	if t == nil {
		return Mark{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, m := range t.marks {
		if m.Index == index && m.Endpoint == endpoint && m.Cluster == cluster && m.Element == element {
			return m, true
		}
	}
	return Mark{}, false
}

// IndexOf is the request element the response entry at position i was
// appended for, false when the trace did not record it.
func (t *Trace) IndexOf(i int) (int, bool) {
	if t == nil {
		return 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if i < 0 || i >= len(t.answers) {
		return 0, false
	}
	return t.answers[i], true
}

// End is the origin of the status that ended the interaction as a whole,
// false when none was marked.
func (t *Trace) End() (Origin, bool) {
	if t == nil {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.end, t.end != ""
}

// Dropped is how many marks and answered entries the trace's bound left
// out.
func (t *Trace) Dropped() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dropped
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
