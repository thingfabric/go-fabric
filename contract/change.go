// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import (
	"context"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/datatype"
)

// Origin names where a change of a cluster server's state came from: the
// host's own Set, a controller's write, or a command (with the work the
// server does on its own after it — a transition's steps, a countdown).
// It is the Go form of the session matter.js hands every `$Changed`
// observer with the new and the old value
// (packages/node/src/behavior/state/managed/Datasource.ts:539-541
// ValueObserver, :1704-1707 the notification's params, at 2fc8945be): a host tells its
// own changes from a controller's by it, without keeping a copy of what
// it set.
type Origin uint8

// The origins of a change.
const (
	// OriginUnknown: the server did not say — a server that cannot tell
	// where a change came from, or one that reports through
	// [ChangeNotifier].
	OriginUnknown Origin = iota
	// OriginHostSet: the host set the state (the server's SetAttributes,
	// a typed server's Set). A Set is a command's instead ([OriginCommand])
	// when it is made with the context a command of OperationalState,
	// RvcOperationalState, ServiceArea or ClosureDimension handed the host
	// and the command still runs; any other context makes it the host's,
	// whatever command runs meanwhile.
	OriginHostSet
	// OriginControllerWrite: a controller wrote the attribute.
	OriginControllerWrite
	// OriginCommand: a command the server ran, and what the server does
	// on its own after one.
	OriginCommand
)

// String names the origin.
func (o Origin) String() string {
	switch o {
	case OriginHostSet:
		return "host set"
	case OriginControllerWrite:
		return "controller write"
	case OriginCommand:
		return "command"
	default:
		return "unknown"
	}
}

// Change is one change a cluster server reports: the attributes that
// changed, where the change came from, and the values it changed them from
// and to, as far as the server states them.
//
// A value in it is the change's own, captured in the step that stored it,
// not the state when the listener runs: another change may have been stored
// by then. matter.js hands a `$Changed` observer the new and the old value
// the same way, captured inside the commit and not read again when the
// observer runs (packages/node/src/behavior/state/managed/Datasource.ts:1692-1711
// #noteIfChanged, emitted :1494-1534 emitChanged, at 2fc8945be). It emits once for each
// attribute; here the attributes one act changed are one Change.
//
// Two changes made at the same time by two goroutines may be told in the other
// order than they were stored, unless the server says that it keeps it. The
// last change told is then not the last one stored: a listener that needs the
// state the server is in reads it, one that needs what a change did takes the
// values.
//
// A Change prints and logs without its values ([Change.String],
// [Change.LogValue]): they may be those of an attribute that is sensitive or
// belongs to one fabric.
type Change struct {
	// Attributes are the ids of all attributes that changed, ascending.
	Attributes []datatype.AttributeID
	// Origin is where the change came from.
	Origin Origin
	// Values are the changed values the server states: at most one entry for
	// an attribute, ascending, each of an attribute in Attributes. An
	// attribute of Attributes without an entry has changed to a value the
	// server did not state; a read of it answers the state of that moment,
	// which may be another than the change's. Nothing fills an entry in by
	// such a read. A server that reports through [ChangeNotifier] states no
	// value, and a report of [AttributeReportNotifier] carries none.
	//
	// The slice is the listener's own. What its values point to — a list, a
	// byte string — is shared with the server and the other listeners, and
	// must not be modified; the server replaces it and never changes it in
	// place, and a host that gave the server the list leaves it as it was
	// given. The values are whole: a fabric-scoped list has the entries of
	// every fabric.
	Values []AttributeValue
}

// AttributeValue is what a [Change] states of one attribute. A value has the
// stored form, the one MatterRead answers a local actor with; nil is null.
type AttributeValue struct {
	// ID is the attribute.
	ID datatype.AttributeID
	// New is the value the change stored.
	New any
	// Old is the value New replaced, when HasOld says it is known.
	Old any
	// HasOld is false when the attribute had no value before the change, or
	// when the server does not know the replaced one: a device behind a host
	// port holds it, and reading it there would not be one step with the
	// change.
	HasOld bool
}

// Value returns the value the change gave the attribute id; ok is false when
// the change does not state it ([Change].Values). A null is (nil, true).
func (c Change) Value(id datatype.AttributeID) (v any, ok bool) {
	for i := range c.Values {
		if c.Values[i].ID == id {
			return c.Values[i].New, true
		}
	}
	return nil, false
}

// Old returns the value the attribute id had before the change; ok is false
// when the change does not state it ([AttributeValue].HasOld). A null is
// (nil, true).
func (c Change) Old(id datatype.AttributeID) (v any, ok bool) {
	for i := range c.Values {
		if c.Values[i].ID == id {
			return c.Values[i].Old, c.Values[i].HasOld
		}
	}
	return nil, false
}

// String names the attributes and the origin and counts the stated values; it
// shows none of them.
func (c Change) String() string {
	return fmt.Sprintf("{attributes:%v origin:%v values:%d}", c.Attributes, c.Origin, len(c.Values))
}

// LogValue implements [slog.LogValuer] with what [Change.String] shows.
func (c Change) LogValue() slog.Value {
	return slog.GroupValue(slog.Any("attributes", c.Attributes), slog.String("origin", c.Origin.String()), slog.Int("values", len(c.Values)))
}

// String names the attribute; it shows neither value.
func (v AttributeValue) String() string { return fmt.Sprintf("{attribute:%v}", v.ID) }

// LogValue implements [slog.LogValuer] with what [AttributeValue.String]
// shows.
func (v AttributeValue) LogValue() slog.Value {
	return slog.GroupValue(slog.Any("attribute", v.ID))
}

// originKey is the context key of a request's origin.
type originKey struct{}

// ModuleRequestKey marks originKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (originKey) ModuleRequestKey() {}

// WithOrigin returns ctx carrying the origin of the request it serves: the
// dispatcher stamps a controller's write with [OriginControllerWrite] and
// a command with [OriginCommand] before it hands them to a cluster
// server, so a server that reports a change from inside the request reads
// where it came from with [OriginFrom].
func WithOrigin(ctx context.Context, origin Origin) context.Context {
	return context.WithValue(ctx, originKey{}, origin)
}

// OriginFrom returns the origin ctx carries ([WithOrigin]); a context
// without one is the host's ([OriginHostSet]): a change outside a
// controller's request is the host's own.
func OriginFrom(ctx context.Context) Origin {
	if ctx == nil {
		return OriginHostSet
	}
	if o, ok := ctx.Value(originKey{}).(Origin); ok {
		return o
	}
	return OriginHostSet
}
