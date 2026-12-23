// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package logtrace implements the node's tracing port ([contract.Tracer],
// node.Config.Tracer) on the standard library's log/slog: each span ends
// as one record carrying its name, kind, duration, parent and attributes,
// each span event is a record of its own. It needs no dependency beyond
// the standard library and shows the port's shape, as the expvar adapter
// does for the metrics port; a host that exports traces adapts the port to
// its tracing library instead (docs/guides/observability.md §Tracing).
//
// The span rides on the context under this package's own key — a host
// value, which the module passes on to every host callback of the work
// (concept v16 rule T3) — so [SpanID] reads, in a host callback or a slog
// handler, the span the work runs under.
package logtrace

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
)

// Tracer writes spans to a logger. It is safe for concurrent use.
type Tracer struct {
	logger *slog.Logger
	level  slog.Level
	clock  clock.Clock
	ids    atomic.Uint64
}

var _ contract.Tracer = (*Tracer)(nil)

// Options configure a [Tracer]. The zero value logs at Info and measures
// with the system clock.
type Options struct {
	// Level is the level of the span records; a span is recorded only
	// when the logger is enabled for it.
	Level slog.Level
	// Clock measures the durations, by its monotonic reading; nil is
	// [clock.System].
	Clock clock.Clock
}

// New returns a tracer writing to logger; a nil logger is slog.Default().
func New(logger *slog.Logger, opts Options) *Tracer {
	if logger == nil {
		logger = slog.Default()
	}
	c := opts.Clock
	if c == nil {
		c = clock.System{}
	}
	return &Tracer{logger: logger, level: opts.Level, clock: c}
}

// spanKey is the context key of the span: a host value, not the module's.
type spanKey struct{}

// SpanID returns the id of the span ctx carries, and false when it
// carries none of this package's.
func SpanID(ctx context.Context) (uint64, bool) {
	if ctx == nil {
		return 0, false
	}
	s, ok := ctx.Value(spanKey{}).(*span)
	if !ok {
		return 0, false
	}
	return s.id, true
}

// StartSpan implements [contract.Tracer].
func (t *Tracer) StartSpan(ctx context.Context, name string, start contract.SpanStart) (context.Context, contract.Span) {
	s := &span{
		t:         t,
		ctx:       ctx,
		id:        t.ids.Add(1),
		name:      name,
		kind:      start.Kind,
		start:     t.clock.Monotonic(),
		recording: t.logger.Enabled(ctx, t.level),
	}
	if p, ok := SpanID(ctx); ok {
		s.parent = p
	}
	for _, l := range start.Links {
		if id, ok := SpanID(l); ok {
			s.links = append(s.links, int64(id)) //nolint:gosec // span ids count from one; never past MaxInt64
		}
	}
	return context.WithValue(ctx, spanKey{}, s), s
}

// span is one span; the module calls its methods from one goroutine at a
// time (contract.Span).
type span struct {
	t         *Tracer
	ctx       context.Context //nolint:containedctx // the record's context: the values a slog handler reads
	id        uint64
	parent    uint64
	name      string
	kind      contract.SpanKind
	start     time.Duration
	links     []int64
	attrs     []slog.Attr
	err       error
	recording bool
	ended     atomic.Bool
}

func (s *span) Recording() bool { return s.recording }

func (s *span) SetAttributes(attrs ...slog.Attr) {
	if s.recording {
		s.attrs = append(s.attrs, attrs...)
	}
}

func (s *span) AddEvent(name string, attrs ...slog.Attr) {
	if !s.recording {
		return
	}
	rec := make([]slog.Attr, 0, len(attrs)+2)
	rec = append(rec, slog.Uint64("span_id", s.id), slog.String("event", name))
	rec = append(rec, attrs...)
	s.t.logger.LogAttrs(s.ctx, s.t.level, "span event", rec...)
}

func (s *span) Fail(err error) { s.err = err }

func (s *span) End() {
	if s.ended.Swap(true) || !s.recording {
		return
	}
	rec := make([]slog.Attr, 0, len(s.attrs)+7)
	rec = append(rec,
		slog.String("name", s.name),
		slog.String("kind", s.kind.String()),
		slog.Uint64("span_id", s.id),
		slog.Duration("took", s.t.clock.Monotonic()-s.start),
	)
	if s.parent != 0 {
		rec = append(rec, slog.Uint64("parent", s.parent))
	}
	if len(s.links) > 0 {
		rec = append(rec, slog.Any("links", s.links))
	}
	if s.err != nil {
		rec = append(rec, slog.Any("err", s.err))
	}
	rec = append(rec, s.attrs...)
	s.t.logger.LogAttrs(s.ctx, s.t.level, "span", rec...)
}
