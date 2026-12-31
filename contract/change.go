// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"

	"thingfabric.dev/go-fabric/datatype"
)

// Origin names where a change of a cluster server's state came from: the
// host's own Set, a controller's write, or a command (with the work the
// server does on its own after it — a transition's steps, a countdown).
// It is the Go form of the session matter.js hands a `$Changed` observer of a
// server's commit with the new and the old value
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
// #noteIfChanged, emitted by postCommit, :1494-1534, at 2fc8945be). It emits once for each
// attribute; here the attributes one act changed are one Change.
//
// A server that states values tells its changes one at a time and in the order it
// stored them, so the last one told is the last one stored. A change made from
// inside a listener is told after the listeners of the running change; one a
// goroutine makes while another is telling is told by that one, and a host's own
// Set may have returned before.
//
// A Change prints, logs and marshals without its values ([Change.Format],
// [Change.LogValue], [Change.MarshalJSON]), whatever the verb and wherever it is
// nested but in an unexported field, which fmt prints without asking: they may be
// those of an attribute that is sensitive or belongs to one fabric. Whoever wants
// them takes them field by field.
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
	// place. A list a host gave a server built on cluster/specserver is that
	// server's copy; what its entries point to stays shared with the host, who
	// leaves it as it was given. The values are whole: a fabric-scoped list, such as
	// Binding or the RegisteredClients of IcdManagement, has the rows of every
	// fabric. A host that hands a change on to a client of one fabric takes the
	// rows of that fabric out of it (FabricIndex) first.
	Values []AttributeValue
}

// AttributeValue is what a [Change] states of one attribute. A value has the
// stored form, the one MatterRead answers a local actor with; nil is null. For an
// attribute a host port answers (cluster/specserver's Source) it is what the
// server stored, which no read shows while the port answers.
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

// Format implements [fmt.Formatter]: every verb and flag prints
// [Change.String].
func (c Change) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// MarshalJSON writes what [Change.String] shows. It is what a handler or an
// encoder reaches that finds a Change inside another value.
func (c Change) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Attributes []datatype.AttributeID `json:"attributes"`
		Origin     string                 `json:"origin"`
		Values     int                    `json:"values"`
	}{c.Attributes, c.Origin.String(), len(c.Values)})
}

// LogValue implements [slog.LogValuer] with what [Change.String] shows.
func (c Change) LogValue() slog.Value {
	return slog.GroupValue(slog.Any("attributes", c.Attributes), slog.String("origin", c.Origin.String()), slog.Int("values", len(c.Values)))
}

// String names the attribute; it shows neither value.
func (v AttributeValue) String() string { return fmt.Sprintf("{attribute:%v}", v.ID) }

// Format implements [fmt.Formatter]: every verb and flag prints
// [AttributeValue.String].
func (v AttributeValue) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, v.String()) }

// MarshalJSON writes what [AttributeValue.String] shows.
func (v AttributeValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Attribute datatype.AttributeID `json:"attribute"`
	}{v.ID})
}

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
