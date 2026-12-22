// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package tracetest is a test's [contract.Tracer]: a [Recorder] that
// keeps every span with its parent, links, attributes, events and
// outcome, and fails the test on anything the port forbids — a span name,
// an event name or an attribute key outside contract's named sets, a span
// ended twice, an attribute after the end, a nil failure (concept v16
// rules T6, D).
//
// The recorder plays the host: its span rides on the context under the
// recorder's own key, a host value hostcall.Enter lets through (rule T3),
// so a test reads the span a host callback runs under with
// [SpanFromContext].
package tracetest

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// spanKey is the recorder's context key: a host value, not the module's
// (internal/hostcall's key guard lists it as host-side).
type spanKey struct{}

// Record is one span as the recorder saw it.
type Record struct {
	// ID numbers the spans in the order they began, from 1.
	ID int
	// Parent is the ID of the span the start context carried, 0 for a
	// root.
	Parent int
	Name   string
	Kind   contract.SpanKind
	// Links are the IDs of the linked contexts' spans.
	Links []int
	// Attrs holds the last value set per key.
	Attrs map[string]slog.Value
	// Events are the events in the order they were added.
	Events []Event
	// Err is the error Fail marked the span with, nil if none.
	Err error
	// Ended reports whether End ran.
	Ended bool
}

// Event is one span event.
type Event struct {
	Name  string
	Attrs map[string]slog.Value
}

// Recorder is a [contract.Tracer] for tests. Its fields configure it and
// are set before the first span.
type Recorder struct {
	// NotRecording makes every span report Recording false, as a
	// sampled-out span does.
	NotRecording bool
	// Return, when set, chooses the context StartSpan hands back: it gets
	// the module's context and the one carrying the span. A hostile
	// tracer returns context.Background, a cancelled context, nil or a
	// context with a forged value; rule T2 must hold either way.
	Return func(module, withSpan context.Context) context.Context

	tb    testing.TB
	names map[string]bool
	keys  map[string]bool
	evts  map[string]bool

	mu    sync.Mutex
	spans []*Record
}

// New returns a recorder that reports violations to tb.
func New(tb testing.TB) *Recorder {
	tb.Helper()
	set := func(s []string) map[string]bool {
		m := make(map[string]bool, len(s))
		for _, v := range s {
			m[v] = true
		}
		return m
	}
	return &Recorder{
		tb:    tb,
		names: set(contract.SpanNames()),
		keys:  set(contract.TraceAttrKeys()),
		evts:  set(contract.SpanEventNames()),
	}
}

// StartSpan records a span; it implements [contract.Tracer].
func (r *Recorder) StartSpan(ctx context.Context, name string, start contract.SpanStart) (context.Context, contract.Span) {
	r.tb.Helper()
	if !r.names[name] {
		r.tb.Errorf("tracetest: span name %q is not in contract.SpanNames", name)
	}
	parent, _ := ctx.Value(spanKey{}).(*span)
	r.mu.Lock()
	rec := &Record{ID: len(r.spans) + 1, Name: name, Kind: start.Kind, Attrs: map[string]slog.Value{}}
	if parent != nil {
		rec.Parent = parent.rec.ID
	}
	for _, l := range start.Links {
		if l == nil {
			continue
		}
		if ls, ok := l.Value(spanKey{}).(*span); ok {
			rec.Links = append(rec.Links, ls.rec.ID)
		}
	}
	r.spans = append(r.spans, rec)
	r.mu.Unlock()
	s := &span{r: r, rec: rec}
	withSpan := context.WithValue(ctx, spanKey{}, s)
	if r.Return != nil {
		return r.Return(ctx, withSpan), s
	}
	return withSpan, s
}

// Spans returns a copy of every span recorded so far, in the order they
// began.
func (r *Recorder) Spans() []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Record, len(r.spans))
	for i, s := range r.spans {
		out[i] = s.copy()
	}
	return out
}

// Named returns the spans named name, in the order they began.
func (r *Recorder) Named(name string) []Record {
	var out []Record
	for _, s := range r.Spans() {
		if s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

// Span returns the span id, and false when there is none.
func (r *Recorder) Span(id int) (Record, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id < 1 || id > len(r.spans) {
		return Record{}, false
	}
	return r.spans[id-1].copy(), true
}

// Open returns the spans not ended.
func (r *Recorder) Open() []Record {
	var out []Record
	for _, s := range r.Spans() {
		if !s.Ended {
			out = append(out, s)
		}
	}
	return out
}

// RequireEnded fails the test naming every span not ended.
func (r *Recorder) RequireEnded(tb testing.TB) {
	tb.Helper()
	for _, s := range r.Open() {
		tb.Errorf("tracetest: span %d %s (parent %d) was never ended", s.ID, s.Name, s.Parent)
	}
}

// SpanFromContext returns the ID of the span ctx carries — the recorder's
// span a host callback runs under — and false when it carries none.
func SpanFromContext(ctx context.Context) (int, bool) {
	if ctx == nil {
		return 0, false
	}
	s, ok := ctx.Value(spanKey{}).(*span)
	if !ok {
		return 0, false
	}
	return s.rec.ID, true
}

func (rec *Record) copy() Record {
	c := *rec
	c.Links = slices.Clone(rec.Links)
	c.Attrs = make(map[string]slog.Value, len(rec.Attrs))
	for k, v := range rec.Attrs {
		c.Attrs[k] = v
	}
	c.Events = make([]Event, len(rec.Events))
	for i, e := range rec.Events {
		c.Events[i] = Event{Name: e.Name, Attrs: make(map[string]slog.Value, len(e.Attrs))}
		for k, v := range e.Attrs {
			c.Events[i].Attrs[k] = v
		}
	}
	return c
}

// span is one recorded span.
type span struct {
	r   *Recorder
	rec *Record
}

func (s *span) Recording() bool { return !s.r.NotRecording }

func (s *span) attrs(where string, attrs []slog.Attr) map[string]slog.Value {
	m := make(map[string]slog.Value, len(attrs))
	for _, a := range attrs {
		if !s.r.keys[a.Key] {
			s.r.tb.Errorf("tracetest: %s of span %s: key %q is not in contract.TraceAttrKeys", where, s.rec.Name, a.Key)
		}
		m[a.Key] = a.Value.Resolve()
	}
	return m
}

func (s *span) SetAttributes(attrs ...slog.Attr) {
	m := s.attrs("SetAttributes", attrs)
	s.r.mu.Lock()
	defer s.r.mu.Unlock()
	if s.rec.Ended {
		s.r.tb.Errorf("tracetest: SetAttributes on span %s after End", s.rec.Name)
	}
	for k, v := range m {
		s.rec.Attrs[k] = v
	}
}

func (s *span) AddEvent(name string, attrs ...slog.Attr) {
	if !s.r.evts[name] {
		s.r.tb.Errorf("tracetest: event %q of span %s is not in contract.SpanEventNames", name, s.rec.Name)
	}
	m := s.attrs("AddEvent", attrs)
	s.r.mu.Lock()
	defer s.r.mu.Unlock()
	if s.rec.Ended {
		s.r.tb.Errorf("tracetest: AddEvent on span %s after End", s.rec.Name)
	}
	s.rec.Events = append(s.rec.Events, Event{Name: name, Attrs: m})
}

func (s *span) Fail(err error) {
	s.r.mu.Lock()
	defer s.r.mu.Unlock()
	if err == nil {
		s.r.tb.Errorf("tracetest: Fail(nil) on span %s", s.rec.Name)
	}
	if s.rec.Ended {
		s.r.tb.Errorf("tracetest: Fail on span %s after End", s.rec.Name)
	}
	s.rec.Err = err
}

func (s *span) End() {
	s.r.mu.Lock()
	defer s.r.mu.Unlock()
	if s.rec.Ended {
		s.r.tb.Errorf("tracetest: span %s ended twice", s.rec.Name)
	}
	s.rec.Ended = true
}
