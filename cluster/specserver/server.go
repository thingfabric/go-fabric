// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// Server errors; each error [New], [Server.Set] or [Server.EmitEvent]
// returns wraps one of these (or one of [NewElements]'s).
var (
	// ErrFabricScoped: the selection serves a fabric-scoped attribute
	// (access "F"), whose value is one list per fabric; the generated
	// server holds one value per attribute. Scoping a read is not the
	// server's part: the dispatcher scopes every fabric-scoped attribute
	// of the model, whatever the server returns.
	ErrFabricScoped = errors.New("specserver: fabric-scoped attributes are not supported by the generated server")
	// ErrNotServed: a value for an attribute the instance does not serve.
	ErrNotServed = errors.New("specserver: attribute not served")
	// ErrInvalidValue: a value outside the attribute's type or constraint.
	ErrInvalidValue = errors.New("specserver: value outside the attribute's type or constraint")
	// ErrNotEmitted: an event the instance's EventList does not hold.
	ErrNotEmitted = errors.New("specserver: event not in EventList")
	// ErrMissingHandler: a command the conformance makes mandatory for
	// the feature selection, or an optional one [Selection.Commands]
	// selects, has no handler in [Config.Handlers] (and
	// [Config.Unimplemented] is not set).
	ErrMissingHandler = errors.New("specserver: accepted command has no handler")
	// ErrNotMounted: an event emitted while the server is not in the
	// topology — before it knows its endpoint or has an emitter, or after
	// the bridge withdrew its emitter ([Server.EmitEvent]).
	ErrNotMounted = errors.New("specserver: the server is not mounted (no endpoint, or no event emitter)")
)

// Source is the optional read port for attributes the device owns: a
// value it answers takes precedence over the server's stored one.
//
// MatterAttribute is a provider the host may answer with I/O, so it takes
// the context of the read, first, with its cancellation: an IM read's
// request context — the accessing subject and the host's HandlerContext
// values — ends when the request does, or the bridge stops; a read with
// no request behind it (a typed server's Get, a change's State, a
// constraint naming a sibling, the comparison with the held value) has
// the caller's context with the internal subject. A read made inside a
// host call that changes module state ([Server.Set] and its siblings) has
// that call's entered context, which carries no cancellation and no
// deadline: stopping the node does not end it. A cancelled read is the
// Source's to answer: a value it cannot read is no answer (false), and
// the stored value is served, or with [Config.SourceOnly] none: the read
// fails.
type Source interface {
	MatterAttribute(ctx context.Context, attrID datatype.AttributeID) (any, bool)
}

// Sink is the optional write port: told about every controller write that
// passed the definition's checks, the [Config.WriteRule] and the
// host's veto and changes the value the server holds, before the server
// stores it; an error refuses the write and leaves the stored value as it
// was, and answers the write with the IM status it carries, FAILURE when
// it carries none. A write of the held value reaches no Sink and
// answers unchanged (matter.js observes no field whose value is equal,
// Datasource.ts:1615-1616 and :1695 at 2fc8945be).
//
// value is the stored form described on [Server] — the Go type of the
// attribute's width (a uint32 for an epoch-s, a uint8 for an enum8), nil
// for null, a struct or list as decoded — not the uint64 / int64 /
// float64 [Elements.ValidateWrite] normalises to.
type Sink interface {
	MatterWriteAttribute(ctx context.Context, attrID datatype.AttributeID, value any) error
}

// CommandHandler carries out one accepted command. fields is the decoded
// request payload; the result is the response payload, or nil for a
// status-only command.
type CommandHandler func(ctx context.Context, fields any) (any, error)

// Config carries what a [Server] needs beyond the definition and
// the feature selection.
type Config struct {
	// Source optionally answers reads ahead of the stored values.
	Source Source
	// SourceOnly says that the Source alone has the values: a read it does not
	// answer has failed, and no stored value or model default stands in for it.
	SourceOnly bool
	// Sink is optionally told about controller writes.
	Sink Sink
	// WriteRule is the cluster author's rule on a controller write: called
	// by [Server.MatterWrite] after the definition's checks and before the
	// comparison with the held value — on every write, a write of the held
	// value included — with the value in its stored form. An error refuses
	// the write and answers it with the IM status it carries, FAILURE when
	// it carries none. [Server.SetBeforeWrite] and the typed server's
	// OnWrite never replace it: a host cannot remove a server's own rule.
	// It is the shape of a schema validator; a rule ported from a matter.js
	// `$Changing` reactor, which a held value never reaches, belongs behind
	// the comparison — in the veto ([Server.SetBeforeWrite]).
	WriteRule func(ctx context.Context, attrID datatype.AttributeID, value any) error
	// Initial holds the values the server starts with, checked as
	// [Server.Set] checks a value.
	Initial map[datatype.AttributeID]any
	// Handlers holds the command handlers, by request command id. Every
	// command the conformance makes mandatory for the feature selection,
	// and every optional one [Selection.Commands] selects, must have one, or
	// construction fails with [ErrMissingHandler] naming each command that
	// has none: a selected command that nothing implements would otherwise
	// drop out of AcceptedCommandList with no word. With
	// [Config.Unimplemented] an accepted command without a handler is
	// allowed and left out of AcceptedCommandList (and its response out of
	// GeneratedCommandList) until [Server.Handle] registers one: the lists
	// name the commands the server implements.
	Handlers map[datatype.CommandID]CommandHandler
	// Clock is the time source of the quieter attributes' report throttles
	// ([spec.Attribute.QuietInterval]); nil is [clock.System].
	Clock clock.Clock
	// Unimplemented marks every accepted command Handlers leaves out as
	// the generated behavior's unimplemented one (matter.js
	// Behavior.unimplemented): construction does not fail on a mandatory
	// one, and the command stays out of AcceptedCommandList (and its
	// response out of GeneratedCommandList) until [Server.Handle]
	// registers it — matter.js's non-strict validation
	// (ValidatedElements.ts:106-108, :341-343, :361-368 at 2fc8945be). The
	// device layer's generated default server is such a stub.
	Unimplemented bool
	// AroundStore, optional, is the server's own reaction to its stores:
	// every path that stores attribute values runs through it
	// ([AroundStore]). Set once at construction, never replaced.
	AroundStore AroundStore
}

// AroundStore is a server's own reaction around a store of attribute
// values — a save that must succeed first, an event the change emits, a
// mutex that serialises the store with what follows it. A server that
// wraps a [Server] sets it in [Config.AroundStore] instead of shadowing
// the store methods, so no store path can pass the reaction by: it runs
// for [Server.Set], [Server.SetAttributes], [Server.SetAttributesFrom],
// [Server.SetAttributesKept], [Tx.SetAttributes], [Tx.SetAttributesKept]
// and [Server.MatterWrite], each call once — one host set's Set, one
// controller write — whichever type the method is reached through.
//
// call names the store: its path ([StorePath]) — which the reaction
// reads instead of inferring it from the origin, as a host may set with
// any origin, [contract.OriginControllerWrite] included —, its origin and
// its values. ctx is the write's — the controller request's — and for a
// Set the host's, as the module's host-call entry left it: cancel-free,
// with no module request value (internal/hostcall.Enter).
//
// store carries the call out — the checks, the store, the notification,
// in a [Tx] the collection for its Commit — and returns its error; the
// reaction calls it at most once (a second call returns an error and
// stores nothing). keep, when not nil, is the reaction's step inside the
// store, as [Server.SetAttributesKept] takes one: it runs under the
// server's lock, in the hold that stores the values and queues their
// notification, after the keep step of a [Server.SetAttributesKept]
// call, and reads through stored the values the server holds now —
// valid only while keep runs. keep must not call the server nor block; a
// store that stores nothing (a refused call, a controller's write of the
// value the server holds) runs it not at all.
//
// The call's error is the reaction's, and store's whenever store failed:
// a reaction that returns nil after a failed store returns store's error,
// and one that returns without calling store refuses the call — with its
// error, or with [ErrNotStored] when it gave none, so no call
// reports success for a store that did not run (a controller's write is
// answered FAILURE then).
//
// The reaction runs outside the server's lock and may call the server,
// as a change listener may: a Set or write it makes on the same server is
// a call of its own and runs the reaction again. A lock the reaction
// holds across store is held while the change listeners are told — store
// tells them on the caller's goroutine — so it must be one no listener
// and no Sink path takes; what must follow the store in order belongs in
// keep and in a queue the reaction empties after store returned.
type AroundStore func(ctx context.Context, call StoreCall, store func(keep func(stored Siblings)) error) error

// StoreCall is the store an [AroundStore] reaction runs around.
type StoreCall struct {
	// Path is the path the store runs on.
	Path StorePath
	// Origin is the store's: a Set's as given,
	// [contract.OriginControllerWrite] for a write.
	Origin contract.Origin
	// Values are the attributes the call stores, as given: a Set's patch
	// ([Patch.AttributeValues]) before its checks, a controller write's
	// attribute and value as [Server.MatterWrite] received them. The
	// map is the reaction's to read, not to change.
	Values map[datatype.AttributeID]any
}

// StorePath is the path a store runs on ([StoreCall]).
type StorePath uint8

const (
	// StoreSet is a host's Set: [Server.Set], [Server.SetAttributes],
	// [Server.SetAttributesFrom], [Server.SetAttributesKept].
	StoreSet StorePath = iota + 1
	// StoreTx is a Set as a part of a host set: [Tx.SetAttributes],
	// [Tx.SetAttributesKept].
	StoreTx
	// StoreWrite is a controller's write, [Server.MatterWrite]: the
	// host's veto and the Sink run inside store, before the value is
	// stored.
	StoreWrite
)

// Server is a complete [contract.ClusterServer] for a cluster whose
// server matter.js derives from the model alone — the case of
// packages/node/src/behaviors/fixed-label/FixedLabelServer.ts
// (`export class FixedLabelServer extends FixedLabelBehavior {}`): the
// element lists come from the definition and the feature selection
// (packages/node/src/behavior/cluster/ValidatedElements.ts, the embedded
// [Elements]), a value — written by a controller or set by the host — is
// checked against the model, and the state is the attribute values,
// starting at the model's defaults. It stores them, dispatches commands
// to registered handlers, emits events with the definition's priority and
// reports changes with a data-version bump and an attribute-change
// notification.
//
// Values are kept in the Go type of the attribute's width: uint8 to
// uint64 for an unsigned integer, enum or bitmap, int8 to int64 for a
// signed one, float32 or float64, bool, string, []byte; nil for null.
// Struct and list values are kept as given and must not be changed after
// they are handed over.
type Server struct {
	*Elements
	// changes are the server's change and report listeners. Not embedded:
	// a host reports a change through [Server.Set], [Server.MarkChanged] or
	// [Server.MarkQuietChanged], which check it and advance the data
	// version, never by telling the listeners directly.
	changes cluster.AttributeChanges

	embedded contract.DataVersionTracker
	source   Source
	// sourceOnly is [Config.SourceOnly].
	sourceOnly bool
	sink       Sink

	// rule is the cluster author's write rule ([Config.WriteRule]);
	// set once at construction, never replaced.
	rule func(ctx context.Context, attrID datatype.AttributeID, value any) error
	// aroundStore is the server's reaction to its stores
	// ([Config.AroundStore]); set once at construction, never replaced.
	aroundStore AroundStore

	// mu guards beforeWrite, emitter, endpoint, mounted, handlers and
	// values.
	mu          sync.Mutex
	beforeWrite func(ctx context.Context, attrID datatype.AttributeID, value any) error
	values      map[datatype.AttributeID]any
	// gen counts the stores that changed values; a check against the
	// state takes it first and stores only while it has not moved
	// ([Server.storeWith]), so a value is judged against the state it
	// enters.
	gen      uint64
	handlers map[datatype.CommandID]CommandHandler
	// own are the handlers construction was given ([Config.Handlers]),
	// which [Server.Handle] with a nil handler restores.
	own map[datatype.CommandID]CommandHandler
	// stubs are the mandatory commands construction found unimplemented
	// ([Config.Unimplemented]) — the ones
	// [Server.UnimplementedMandatoryCommands] reports while they have no
	// handler. Every accepted command without a handler is unlisted
	// ([Server.unimplementedLocked]), a stub or not.
	stubs   []datatype.CommandID
	emitter contract.EventEmitter
	// endpoint is the endpoint the server is mounted on, known once
	// mounted ([Server.SetEndpoint]).
	endpoint datatype.EndpointNumber
	mounted  bool

	// quiet holds the report throttle of every served quieter attribute,
	// by id; set at construction, read-only after.
	quiet map[datatype.AttributeID]*quietAttr
	// reportsQuiet, when set, decides in the throttles' place whether a
	// stored change of a quieter attribute is reported ([changetx.Quiet]).
	reportsQuiet func(origin contract.Origin, attrID datatype.AttributeID, old, now any) bool

	// commit, guarded by mu, collects while a controller's write runs its
	// host veto and Sink the attributes a Set made meanwhile changed: they
	// are the write's commit ([writeCommit]).
	commit *writeCommit
	// holder is the commit whose write holds the server's commit window
	// and free closes when it leaves it; both guarded by windowGraph
	// (write_window.go).
	holder *writeCommit
	free   chan struct{}

	// storedForTests and leftForTests, nil in production, let this
	// package's tests stop a Set between its store and its notification
	// and a write between leaving its window and advancing the version.
	storedForTests, leftForTests func()
	// judgedForTests, nil in production, runs in a Set between judging
	// its values and storing them.
	judgedForTests func()
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Server)(nil)
	_ contract.ClusterDataVersion      = (*Server)(nil)
	_ contract.AttributeChangeNotifier = (*Server)(nil)
	_ contract.EventReceiver           = (*Server)(nil)
	_ contract.EndpointReceiver        = (*Server)(nil)
	_ contract.AttributeReportNotifier = (*Server)(nil)
	_ contract.Lifecycle               = (*Server)(nil)
	_ CommandImplementationReporter    = (*Server)(nil)
)

// New binds def to opts as [NewElements] does and returns a server holding
// cfg.Initial; a served attribute cfg.Initial leaves out starts at the
// definition's default, and is absent when the definition states none.
// A selection that serves a fabric-scoped attribute is refused
// ([ErrFabricScoped]) — the server holds one value per attribute, not one
// per fabric — and an unserved one does not matter; the dispatcher scopes
// every fabric-scoped attribute of the model, whatever a server returns.
func New(def *spec.Cluster, opts Selection, cfg Config) (*Server, error) {
	inst, err := NewElements(def, opts)
	if err != nil {
		return nil, err
	}
	for _, id := range inst.attrs {
		if a := def.Attribute(id); a.Access.Fabric == spec.FabricScoped {
			return nil, fmt.Errorf("%w: %s attribute %s", ErrFabricScoped, def.Name, a.Name)
		}
	}
	s := &Server{
		Elements: inst,
		source:   cfg.Source, sourceOnly: cfg.SourceOnly,
		sink:     cfg.Sink,
		values:   map[datatype.AttributeID]any{},
		handlers: map[datatype.CommandID]CommandHandler{},

		rule:        cfg.WriteRule,
		aroundStore: cfg.AroundStore,
	}
	s.initQuiet(cfg.Clock)
	// A command the conformance requires is fatal at construction when it
	// has no implementation. Mirrors matter.js
	// packages/node/src/behavior/cluster/ValidatedElements.ts:331-333,357-370
	// at 2fc8945be (requireCommand, #validateRequiredCommands: "Implementation
	// missing", fatal) — rather than advertising it in AcceptedCommandList
	// and answering UNSUPPORTED_COMMAND at invoke.
	for id, fn := range cfg.Handlers {
		if fn != nil {
			s.handlers[id] = fn
		}
	}
	s.own = maps.Clone(s.handlers)
	// Every mandatory command without a handler is named, not the first
	// alone: matter.js records a fatal error per command and reports them
	// together (ValidatedElements.ts:357-372 #validateRequiredCommands,
	// report :154-180 at 2fc8945be). An optional command the selection
	// names without a handler is refused too, unless the server is the
	// generated behavior (Unimplemented): it would be left out of
	// AcceptedCommandList, so the selection would have no effect and
	// nothing would say so.
	var missing []error
	for _, id := range inst.accepted {
		required := slices.Contains(inst.required, id)
		switch {
		case s.handlers[id] != nil:
		case cfg.Unimplemented:
			if required {
				s.stubs = append(s.stubs, id)
			}
		case required:
			missing = append(missing, fmt.Errorf("%w: %s command %s (0x%02X)", ErrMissingHandler, def.Name, def.Command(id, spec.Request).Name, id))
		default:
			missing = append(missing, fmt.Errorf("%w: %s optional command %s (0x%02X), selected by Options.Commands", ErrMissingHandler, def.Name, def.Command(id, spec.Request).Name, id))
		}
	}
	if err := errors.Join(missing...); err != nil {
		return nil, err
	}
	for _, id := range inst.attrs {
		if v, ok := defaultValue(def.Attribute(id)); ok {
			s.values[id] = v
		}
	}
	for _, id := range slices.Sorted(maps.Keys(cfg.Initial)) {
		v, err := s.check(id, cfg.Initial[id])
		if err != nil {
			return nil, err
		}
		s.values[id] = ownList(v)
	}
	// An "in" constraint names a sibling, so it is judged once every
	// initial value is in place, not in id order — matter.js validates the
	// whole state after the initializer has run. Mirrors matter.js
	// packages/node/src/behavior/internal/ServerBehaviorBacking.ts:50-68
	// (invokeInitializer: finalizeState → datasource.validate, at 2fc8945be). So is a
	// bound that names a sibling ("holdTimeLimits.holdTimeMin to …",
	// DotQualifiedConstraintTest.ts at 2fc8945be): an initial value is held
	// to it with every sibling in place ([Server.checkInState]).
	for _, id := range inst.attrs {
		if _, initial := cfg.Initial[id]; initial {
			if err := s.checkInState(id, s.values[id], s.peers); err != nil {
				return nil, err
			}
			continue
		}
		if err := s.checkIn(id, s.values[id], s.peers); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidValue, err)
		}
	}
	return s, nil
}

// checkIn holds v to attrID's "in" constraint, if it states one; a null or
// absent value is not judged.
func (s *Server) checkIn(attrID datatype.AttributeID, v any, peers Siblings) error {
	a := s.def.Attribute(attrID)
	if a == nil || a.Constraint.In == "" || v == nil {
		return nil
	}
	if !s.inPeer(a.Constraint.In, v, peers) {
		return spec.Errorf(contract.StatusConstraintError, "%s: %s %v is none of those %q lists", s.def.Name, a.Name, v, a.Constraint.Text)
	}
	return nil
}

func (s *Server) tracker() *contract.DataVersionTracker { return &s.embedded }

// bump advances the data version once.
func (s *Server) bump() { s.tracker().Bump() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb
// sees every change at once.
func (s *Server) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeChange(cb)
}

// OnAttributeReport implements [contract.AttributeReportNotifier]: cb
// sees the changes that go on the wire — a quieter attribute's by its
// throttle.
func (s *Server) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeReport(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *Server) SettleChanges(ctx context.Context) { s.changes.SettleChanges(ctx) }

// MatterDataVersion implements [contract.ClusterDataVersion]: the
// server's own version, the wire's on the
// root endpoint and the Aggregator only.
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.tracker().Current() }

// MatterRead implements [contract.ClusterServer]: FeatureMap and
// ClusterRevision, then — for a served attribute — the Source's value,
// then the stored one, unless the Source alone has the values
// ([Config.SourceOnly]). An attribute neither answers is absent.
func (s *Server) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.Serves(attrID) {
		return nil, false
	}
	if s.source != nil {
		if v, ok := s.source.MatterAttribute(ctx, attrID); ok || s.sourceOnly {
			return v, ok
		}
	}
	return s.Value(attrID)
}

// snapshotRead is [Server.MatterRead] over the stored values as one store
// left them: they are copied under s.mu in one step, as a store writes
// them ([Server.storeWith]). FeatureMap, ClusterRevision and the served
// set are fixed at construction; the [Source] answers at the read, ahead
// of the copy, as MatterRead asks it, under ctx. The copy is shallow: a
// stored value is replaced by a store, never changed in place.
func (s *Server) snapshotRead(ctx context.Context) func(datatype.AttributeID) (any, bool) {
	s.mu.Lock()
	vals := maps.Clone(s.values)
	s.mu.Unlock()
	return func(attrID datatype.AttributeID) (any, bool) {
		if v, ok := s.ReadGlobal(attrID); ok {
			return v, true
		}
		if !s.Serves(attrID) {
			return nil, false
		}
		if s.source != nil {
			if v, ok := s.source.MatterAttribute(ctx, attrID); ok || s.sourceOnly {
				return v, ok
			}
		}
		v, ok := vals[attrID]
		return v, ok
	}
}

// Value returns the stored value of attrID; false when none is stored.
// A [Source]'s answer is not consulted — [Server.MatterRead] is the read
// that asks it first —, so a server whose Source holds an attribute
// answers that attribute's Value itself where its host may ask.
func (s *Server) Value(attrID datatype.AttributeID) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.values[attrID]
	return v, ok
}

// SetBeforeWrite installs fn as the host's write veto, replacing the one
// before; nil removes it. The veto is called by [Server.MatterWrite] after
// the definition's checks, the [Config.WriteRule] and the comparison
// with the held value, and before the Sink and the store, with the value in
// its stored form. A write of the value the server holds calls no veto,
// advances no data version and notifies nothing. An error refuses the write
// and nothing is stored; the error answers the write with the IM status it
// carries, FAILURE when it carries none. It is the hook the generated typed
// server exposes as OnWrite. The server's own rule
// ([Config.WriteRule]) is not touched.
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.mu.Lock()
	s.beforeWrite = fn
	s.mu.Unlock()
}

// peers resolves a sibling attribute a constraint names at construction,
// where no call stands behind the read.
//
//nolint:contextcheck // a local read at construction: no request's fabric may filter what a constraint resolves against
func (s *Server) peers(attrID datatype.AttributeID) (any, bool) {
	return s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
}

// peersIn resolves a sibling attribute a constraint names for a call under
// ctx — a Set's, a controller write's: a [Source] that answers the sibling
// reads it under ctx, with the internal subject, as a local read with no
// accessing fabric to filter what a constraint resolves against.
func (s *Server) peersIn(ctx context.Context) Siblings {
	ctx = contract.WithSubject(ctx, contract.InternalSubject())
	return func(attrID datatype.AttributeID) (any, bool) { return s.MatterRead(ctx, attrID) }
}

// MatterWrite implements [contract.ClusterServer]: [Elements.ValidateWrite]
// answers the status of a write the definition refuses; the
// [Config.WriteRule], when set, may refuse it next; a value the
// server holds then ends the write, unchanged; another goes to the host's
// veto ([Server.SetBeforeWrite]), when set, and to the Sink, each handed
// the value in its stored form, and is stored, and a change bumps the
// data version and is notified.
//
// It names the attributes it changed — attrID when the
// stored value moved, and every attribute a [Server.Set] changed while the
// write's veto and Sink ran (a sibling the Sink moves); none for a write
// of the value the server holds (matter.js Datasource.ts:1692-1700 at
// 2fc8945be: a name is noted only when its value differs). The version
// advances once for the whole list ([writeCommit]).
//
// The write runs through the server's [Config.AroundStore], when set
// ([StoreWrite]); one the reaction refuses changes nothing and is
// answered with the reaction's error, FAILURE when it gave none.
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.write(ctx, attrID, value, nil)
}

// write is [Server.MatterWrite]; to, when not nil, takes the notifications
// ([changetx.Write]).
func (s *Server) write(ctx context.Context, attrID datatype.AttributeID, value any, to *changetx.Telling) ([]datatype.AttributeID, error) {
	if s.aroundStore == nil {
		return s.matterWrite(ctx, attrID, value, nil, to)
	}
	changed := []datatype.AttributeID{}
	err := s.around(ctx, StoreWrite, contract.OriginControllerWrite, map[datatype.AttributeID]any{attrID: value}, func(keep func()) error {
		var err error
		changed, err = s.matterWrite(ctx, attrID, value, keep, to)
		return err
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

// matterWrite is [Server.MatterWrite] inside the server's
// [Config.AroundStore]; keep, when not nil, is the reaction's step in the
// hold that stores the value ([Server.storeWith]); to is [Server.write]'s.
func (s *Server) matterWrite(ctx context.Context, attrID datatype.AttributeID, value any, keep func(), to *changetx.Telling) ([]datatype.AttributeID, error) {
	// The write runs inside the server's commit window: one write's at a
	// time, or the open one of the write whose veto or Sink makes this one
	// ([Server.enterWindow]).
	c, joined, err := s.enterWindow(ctx, to)
	if err != nil {
		return nil, err
	}
	if joined {
		changed, _, err := s.writeIn(ctx, attrID, value, nil, keep)
		return changed, err
	}
	settled := false
	defer func() {
		if settled {
			return
		}
		// A panicking veto or Sink: what a Set changed meanwhile stays
		// changed, so it advances the version once and is told before the
		// panic goes on.
		if len(c.changed) > 0 && c.to == nil {
			s.bump()
		}
		c.release()
	}()
	changed, wrote, err := func() ([]datatype.AttributeID, bool, error) {
		defer s.settleWindow(c)
		return s.writeIn(context.WithValue(ctx, commitKey{}, c), attrID, value, c, keep)
	}()
	settled = true
	if s.leftForTests != nil {
		s.leftForTests()
	}
	// What a Set inside the window changed is told now, after the window
	// is released and the version advanced, so a listener that writes the
	// server again does not wait for the window it was told from.
	if !wrote && len(c.changed) > 0 {
		// A refused write, or one of the held value: what a Set changed
		// meanwhile stays changed and advances the version once.
		if c.to == nil {
			s.bump()
		}
		changed = slices.Compact(slices.Sorted(slices.Values(c.changed)))
		if err != nil {
			changed = nil
		}
	}
	c.release()
	return changed, err
}

// writeIn is a controller write of attrID inside the commit window ctx
// carries: the definition's checks, the author's rule and the comparison
// with the held value — asked here, after the window was entered, so the
// second of two writes of one value finds it held (matter.js notes no
// field whose value is equal, Datasource.ts:1692-1697 at 2fc8945be) — then
// the host's veto and the Sink, and the store. wrote is false when the
// write stored nothing of its own (refused, or the held value). own is the
// commit of the window this write entered, nil for a write that joined an
// open one. keep, when not nil, runs in the hold that stores the value
// ([Server.storeWith]); a write that stores nothing runs it not at all.
func (s *Server) writeIn(ctx context.Context, attrID datatype.AttributeID, value any, own *writeCommit, keep func()) (changed []datatype.AttributeID, wrote bool, err error) {
	at := s.stateGen()
	v, err := s.judgeWrite(ctx, attrID, value)
	if err != nil {
		return nil, false, err
	}
	// The author's rule judges every write, the held value included:
	// matter.js runs a property's schema validator on the assigned value
	// with no comparison to the previous one (StructManager.ts:272 assign,
	// :278-298 validate, :294-297 undo on failure, at 2fc8945be).
	if s.rule != nil {
		if err := s.rule(ctx, attrID, v); err != nil {
			// As given: its IM status when it carries one, FAILURE
			// otherwise (the dispatcher reads no status from the text).
			return nil, false, err
		}
	}
	// The value the server holds reaches no veto and no Sink and stores
	// nothing: matter.js emits `$Changing` only for a returned change, and
	// a deep-equal value is none (Datasource.ts:1405-1408, :1615-1617 at
	// 2fc8945be), and notes no field, advances no version and emits no
	// `$Changed` for it (:1692-1697, :1672-1673, :1702-1708). The store's
	// comparison below, under the lock that stores, stays the deciding
	// one: this check skips only when every answer the server gives equals
	// the value, so a write it lets through at worst stores an equal value
	// and answers unchanged.
	if s.holds(ctx, attrID, v) {
		return []datatype.AttributeID{}, false, nil
	}
	if err := s.runWriteHooks(ctx, attrID, v); err != nil {
		return nil, false, err
	}
	// The window's own write closes the collection before its store: the
	// store advances the version once for what it changed and what the
	// veto and the Sink changed, and its change joins theirs, told
	// once the window is released. A joined write's store adds to the
	// open commit instead ([Server.storeWith]).
	//
	// The write was judged before the veto and the Sink ran; a change a
	// Set stored meanwhile — theirs or another goroutine's — makes it be
	// judged again against the state it is stored into, and a sibling
	// that moved can refuse it then.
	if own == nil {
		// A joined write's store: while the commit it joined is open,
		// its change joins that commit's ([Server.storeWith]).
		for {
			all, stale := s.storeWith(ctx, contract.OriginControllerWrite, map[datatype.AttributeID]any{attrID: v}, belongs{}, &at, keep)
			if !stale {
				return all, true, nil
			}
			at = s.stateGen()
			if _, err := s.judgeWrite(ctx, attrID, value); err != nil {
				return nil, false, err
			}
		}
	}
	for {
		all, stale := s.storeOwn(ctx, attrID, v, own, &at, keep)
		if !stale {
			return all, true, nil
		}
		at = s.stateGen()
		if _, err := s.judgeWrite(ctx, attrID, value); err != nil {
			return nil, false, err
		}
	}
}

// storeOwn stores the write whose window own is, with what a Set changed in it
// meanwhile, unless a change was stored since at. With a [changetx.Telling] the
// window's collection ends, the value is stored and the notifications are
// handed over in one hold of its lock; a stale store opens the collection
// again, so that no change of the window is told out of order.
func (s *Server) storeOwn(ctx context.Context, attrID datatype.AttributeID, v any, own *writeCommit, at *uint64, keep func()) (all []datatype.AttributeID, stale bool) {
	if own.to != nil {
		own.to.Lock.Lock()
		defer own.to.Lock.Unlock()
	}
	s.mu.Lock()
	s.commit = nil
	s.mu.Unlock()
	all, stale = s.storeWith(ctx, contract.OriginControllerWrite, map[datatype.AttributeID]any{attrID: v}, belongs{own: own}, at, keep)
	if own.to == nil {
		return all, stale
	}
	if stale {
		s.mu.Lock()
		s.commit = own
		s.mu.Unlock()
		return nil, true
	}
	own.handOver()
	return all, false
}

// judgeWrite holds a controller's write of attrID to the definition
// against the state as it reads now: [Elements.ValidateWrite] and the
// conformance of a struct's fields; v is the value in its stored form. A
// sibling a constraint names is read under ctx, the write's.
func (s *Server) judgeWrite(ctx context.Context, attrID datatype.AttributeID, value any) (any, error) {
	peers := s.peersIn(ctx)
	v, err := s.ValidateWrite(attrID, value, peers)
	if err != nil {
		return nil, err
	}
	// A struct's fields are held to their conformance as well (matter.js
	// validates the written state,
	// packages/node/src/behavior/state/validation/ValueValidator.ts:375-453).
	if err := s.CheckConformance(attrID, value, peers); err != nil {
		return nil, err
	}
	return stored(s.def.Attribute(attrID).Type, v), nil
}

// runWriteHooks runs the host's veto and the Sink of a controller's write
// of attrID, in that order; the first error refuses the write.
func (s *Server) runWriteHooks(ctx context.Context, attrID datatype.AttributeID, v any) error {
	s.mu.Lock()
	veto := s.beforeWrite
	s.mu.Unlock()
	if veto != nil {
		if err := veto(ctx, attrID, v); err != nil {
			return err
		}
	}
	if s.sink != nil {
		return s.sink.MatterWriteAttribute(ctx, attrID, v)
	}
	return nil
}

// holds reports whether the server holds v for attrID: its stored value
// is v (the comparison [Server.storeWith] makes) and, when a Source answers
// the attribute, the Source's answer — read under ctx, the write's — is v
// too.
func (s *Server) holds(ctx context.Context, attrID datatype.AttributeID, v any) bool {
	s.mu.Lock()
	old, ok := s.values[attrID]
	s.mu.Unlock()
	if !ok || !reflect.DeepEqual(old, v) {
		return false
	}
	if s.source != nil {
		if answer, ok := s.source.MatterAttribute(contract.WithSubject(ctx, contract.InternalSubject()), attrID); ok && !reflect.DeepEqual(answer, v) {
			return false
		}
	}
	return true
}

// Set records a change the device made to attrID. The value is checked
// against the attribute's type and constraint — not its access: the
// device may change what a controller may not write. A change bumps the
// data version and is notified; an equal value changes nothing. For an
// attribute the [Source] answers, the Source wins on read: Set stores and
// reports a value no read shows — report such an attribute with
// [Server.MarkChanged] instead.
//
// ctx is the host's: the call enters it as every host call that changes
// module state does (internal/hostcall.Enter) — its cancellation and
// deadline stripped, every module request value masked, so a context a
// listener or a handler received and handed back makes the call no
// controller's. The call is not abortable: a cancelled ctx changes
// nothing. Its listeners, its reaction ([AroundStore]) and its event
// emitter see the entered context.
func (s *Server) Set(ctx context.Context, attrID datatype.AttributeID, value any) error {
	return s.setAttributesKept(hostcall.Enter(ctx), nil, contract.OriginHostSet, map[datatype.AttributeID]any{attrID: value}, nil)
}

// SetAttributes is [Server.Set] for several attributes at once: every
// value is checked before any is stored, and the changes are reported
// with one data-version bump and one notification, in id order, as the
// host's ([contract.OriginHostSet]). The attributes are the ones patch
// sets ([Patch.AttributeValues]): a cluster's generated Patch, as a
// [Tx] takes it. ctx is the host's, entered as [Server.Set] enters it.
func (s *Server) SetAttributes(ctx context.Context, patch Patch) error {
	return s.SetAttributesFrom(ctx, contract.OriginHostSet, patch)
}

// SetAttributesFrom is [Server.SetAttributes] with the change's origin: a
// self-held server that keeps its state in a Server stores what a
// command made of it with [contract.OriginCommand], so its listeners tell
// it from the host's own Set.
//
// Every value is judged against the state the whole patch makes: a bound
// or an "in" constraint that names a sibling reads the sibling's value in
// the patch when the patch sets it, the stored one otherwise. A coherent new
// range set in one call is therefore accepted, and an incoherent one
// refused, whatever the order of the ids — as [New] judges its
// initial values.
//
// The state judged is the one the patch is stored into: when another Set
// or a controller write stored a change after the patch was judged, the
// patch is judged again against the new state before it is stored, so two
// concurrent changes end as one of them made after the other would — a
// sibling stored meanwhile can refuse the patch. A sibling the [Source]
// answers is read as the Source answers it; a change of it is the host's
// and not tracked here.
//
// ctx is the caller's, entered as [Server.Set] enters it: a self-held
// server that stores a command's result passes the command's context,
// whose values its listeners then see without the request's own (the
// origin says it was a command).
func (s *Server) SetAttributesFrom(ctx context.Context, origin contract.Origin, patch Patch) error {
	return s.setAttributesKept(hostcall.Enter(ctx), nil, origin, patch.AttributeValues(), nil)
}

// SetAttributesKept is [Server.SetAttributesFrom] for a server that keeps
// its own copy of a stored attribute — a table it reads without the
// Server, a derived index, a signal it wakes: keep, when not nil, makes
// that copy follow once the values are stored and before any change
// listener is told, so a listener, and whatever it wakes, reads through
// the server's own accessor the state it is told about. A Set the server
// refuses runs keep not at all, and a Set judged again because another
// change was stored meanwhile runs it once, for the values it stored.
//
// The order holds wherever the Set is told from: keep runs under the
// Server's lock, in the same hold that stores the values and queues their
// notification, so a controller write whose commit is open — which takes
// the Set into its commit and tells it from its own goroutine once it
// left its window — cannot tell it before keep returned. Storing first
// and keeping the copy afterwards holds no such order (a [Tx] does not
// either: a Tx set inside an open write's window is told by the write).
//
// keep is a short, non-blocking update of the caller's own state: it must
// not call the Server or a [Tx] on it — the lock is held and not
// re-entrant — and must not wait on anything that may itself wait on the
// Server; its own mutex, taken after the Server's, is the lock order. It
// reads the values it keeps from its own closure, not from the Server.
//
// The order mirrors matter.js Datasource.ts at 2fc8945be: commit2 makes
// the committed values canonical (:1475-1489, the assignment :1488)
// before postCommit emits the change events (:1520), and a refused
// commit's values never become canonical (rollback, :1539-1540). The
// keep step itself is this module's: a matter.js behavior reads its
// state from the Datasource and keeps no copy beside it.
//
// ctx is the caller's, entered as [Server.Set] enters it.
func (s *Server) SetAttributesKept(ctx context.Context, origin contract.Origin, patch Patch, keep func()) error {
	return s.setAttributesKept(hostcall.Enter(ctx), nil, origin, patch.AttributeValues(), keep)
}

// setAttributesKept is [Server.SetAttributesKept] with the values as a
// map; keep, when not nil, runs under the server's lock, in the hold that
// stores the values and queues their notification ([Server.storeWith]).
// A refused Set runs nothing.
//
// tx, when it collects for this server, is the host set ([Tx]) the Set
// belongs to: the change is stored now and told — and the data version
// advanced — when the set commits tx ([Server.storeWith]).
//
// ctx is the entered context of the host call (internal/hostcall.Enter):
// the reaction, the siblings' reads and the listeners see it.
func (s *Server) setAttributesKept(ctx context.Context, tx *changetx.Tx, origin contract.Origin, values map[datatype.AttributeID]any, keep func()) error {
	path := StoreSet
	if tx != nil {
		path = StoreTx
	}
	return s.around(ctx, path, origin, values, func(reaction func()) error {
		return s.storeSet(ctx, origin, values, keepBoth(keep, reaction), belongs{tx: tx})
	})
}

func init() {
	changetx.Set = func(s *Server, ctx context.Context, origin contract.Origin, values map[datatype.AttributeID]any, add func(tell func())) error {
		return s.around(ctx, StoreSet, origin, values, func(reaction func()) error {
			return s.storeSet(ctx, origin, values, reaction, belongs{add: add})
		})
	}
	changetx.Write = func(s *Server, ctx context.Context, attrID datatype.AttributeID, value any, to changetx.Telling) ([]datatype.AttributeID, error) {
		return s.write(ctx, attrID, value, &to)
	}
	changetx.Quiet = func(s *Server, reports func(origin contract.Origin, attrID datatype.AttributeID, old, now any) bool) {
		s.reportsQuiet = reports
	}
}

// keepBoth is a Set's keep step and then its reaction's, either nil.
func keepBoth(keep, reaction func()) func() {
	switch {
	case keep == nil:
		return reaction
	case reaction == nil:
		return keep
	}
	return func() {
		keep()
		reaction()
	}
}

var (
	// errStoredTwice is store's answer to a second call ([AroundStore]).
	errStoredTwice = errors.New("specserver: AroundStore called store twice")
	// ErrNotStored is a call's answer when its [AroundStore] reaction
	// returned nil without calling store: the call stored nothing. A
	// controller's write is answered FAILURE with it.
	ErrNotStored = errors.New("specserver: AroundStore returned without storing")
)

// around runs fn through the server's [AroundStore], when it has one:
// fn's keep is the reaction's keep step, bound to the server's held
// values, or nil. The call's error is the reaction's, joined with store's
// when the reaction's does not carry it; ErrNotStored when the reaction
// returned nil without calling store.
func (s *Server) around(ctx context.Context, path StorePath, origin contract.Origin, values map[datatype.AttributeID]any, fn func(keep func()) error) error {
	if s.aroundStore == nil {
		return fn(nil)
	}
	var (
		called   bool
		storeErr error
	)
	err := s.aroundStore(ctx, StoreCall{Path: path, Origin: origin, Values: maps.Clone(values)}, func(keep func(stored Siblings)) error {
		if called {
			return errStoredTwice
		}
		called = true
		var held func()
		if keep != nil {
			held = func() { keep(s.heldLocked) }
		}
		storeErr = fn(held)
		return storeErr
	})
	switch {
	case !called && err == nil:
		return ErrNotStored
	case storeErr == nil || errors.Is(err, storeErr):
		return err
	case err == nil:
		return storeErr
	default:
		return errors.Join(err, storeErr)
	}
}

// heldLocked reads a value the server holds itself; the caller holds s.mu
// (an [AroundStore] keep step).
func (s *Server) heldLocked(attrID datatype.AttributeID) (any, bool) {
	v, ok := s.values[attrID]
	return v, ok
}

// storeSet is [Server.setAttributesKept] inside the server's
// [Config.AroundStore]: the checks, the judgement against the state, the
// store, under ctx.
func (s *Server) storeSet(ctx context.Context, origin contract.Origin, values map[datatype.AttributeID]any, keep func(), to belongs) error {
	checked := make(map[datatype.AttributeID]any, len(values))
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.check(id, values[id])
		if err != nil {
			return err
		}
		checked[id] = v
	}
	// The siblings a bound, an "in" constraint or a field's conformance
	// reads are the state with this change applied.
	read := s.peersIn(ctx)
	pending := func(attrID datatype.AttributeID) (any, bool) {
		if v, ok := checked[attrID]; ok {
			return v, true
		}
		return read(attrID)
	}
	for {
		at := s.stateGen()
		for _, id := range slices.Sorted(maps.Keys(checked)) {
			if err := s.checkInState(id, checked[id], pending); err != nil {
				return err
			}
		}
		if s.judgedForTests != nil {
			s.judgedForTests()
		}
		if _, stale := s.storeWith(ctx, origin, checked, to, &at, keep); !stale {
			return nil
		}
	}
}

// stateGen is the count of stores that changed values ([Server.gen]).
func (s *Server) stateGen() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen
}

// check holds a device-side value to the served attribute's type and to
// the parts of its constraint that name no sibling — the checks of
// [Elements.CheckValue], list length and list entries and struct fields
// included — and returns it in its stored form. A bound that names a
// sibling admits here; [Server.checkInState] judges it once the state the
// value enters is known.
//
// The value is first patched with the defaults the feature selection
// makes storage hold ([Elements.PatchDefaults]), as matter.js patches a
// behavior's state over its defaults before it validates it.
func (s *Server) check(attrID datatype.AttributeID, value any) (any, error) {
	if s.Serves(attrID) {
		patched, err := s.PatchDefaults(attrID, value)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidValue, err)
		}
		value = patched
	}
	return s.CheckSet(attrID, value, unresolvedPeers)
}

// unresolvedPeers resolves no sibling: a bound computed from a sibling's
// name admits every value ([Siblings]).
func unresolvedPeers(datatype.AttributeID) (any, bool) { return nil, false }

// checkInState holds a device-side value in its stored form to every check
// that reads the state it enters, with peers resolving that state: its
// type and constraint with the sibling bounds resolved
// ([Elements.CheckValue]) and an "in" constraint. A refusal wraps
// [ErrInvalidValue].
func (s *Server) checkInState(attrID datatype.AttributeID, v any, peers Siblings) error {
	a := s.def.Attribute(attrID)
	if a == nil {
		return fmt.Errorf("%w: %s attribute 0x%04X is not defined", ErrInvalidValue, s.def.Name, attrID)
	}
	if _, err := s.checkValueIn(a.Name, a.Type, a.Quality.Nullable, a.Constraint, specbase.Underlying(v), peers, nameScope{peers: peers, bits: attrID != featureMapAttributeID, conformance: true, enums: true}); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}
	if err := s.checkIn(attrID, v, peers); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}
	return nil
}

// CheckSet checks a value the device sets for attrID — not a controller's
// write: the attribute is served ([ErrNotServed] otherwise) and the value
// fits its type and constraint ([ErrInvalidValue]), whatever its access —
// and returns it in its stored form (nil for null, the Go type of the
// attribute's width). It is the check [Server.Set] applies, for a
// self-held server's [AttributeSetter].
func (i *Elements) CheckSet(attrID datatype.AttributeID, value any, peers Siblings) (any, error) {
	if !i.Serves(attrID) {
		return nil, fmt.Errorf("%w: %s attribute 0x%04X", ErrNotServed, i.def.Name, attrID)
	}
	v, err := i.CheckValue(attrID, value, peers)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}
	return stored(i.def.Attribute(attrID).Type, v), nil
}

// defaultValue is the attribute's model default in its stored form: what
// matter.js starts a behavior's state with (packages/model/src/logic/
// DefaultValue.ts, SelectDefaultValue.ts). A default without a value of its
// own (a reference, a list, octets) and one that does not fit the
// attribute's kind leave the attribute without one.
func defaultValue(a *spec.Attribute) (any, bool) { return defaultOf(a.Type, a.Default) }

// defaultOf is the stated default d of an element of type t in its stored
// form ([defaultValue]); false for one without a value.
func defaultOf(t spec.Type, d spec.Default) (any, bool) {
	switch d := d.(type) {
	case spec.NullDefault:
		return nil, true
	case spec.NumberDefault:
		switch t.Kind {
		case spec.KindUint, spec.KindEnum, spec.KindBitmap:
			if d >= 0 {
				return stored(t, uint64(d)), true
			}
		case spec.KindInt:
			return stored(t, int64(d)), true
		case spec.KindFloat32, spec.KindFloat64:
			return stored(t, float64(d)), true
		default:
		}
	case spec.BoolDefault:
		if t.Kind == spec.KindBool {
			return bool(d), true
		}
	case spec.StringDefault:
		if t.Kind == spec.KindString {
			return string(d), true
		}
	case spec.StructDefault:
		if t.Kind == spec.KindStruct {
			return d.Value, true
		}
	default:
	}
	return nil, false
}

// belongs says what a change of the server is part of, besides the open commit
// it always joins ([writeCommit]); nothing set, it is a change of its own.
type belongs struct {
	// tx is the host set of the change, when it collects for the server ([Tx]).
	tx *changetx.Tx
	// own is the commit of the write whose store it is.
	own *writeCommit
	// add takes the telling, for a server that keeps the order itself
	// ([changetx.Set]).
	add func(tell func())
}

// storeWith stores a commit's values, each that differs from the one held, and
// returns the attributes that changed, sorted, each once: for a controller
// write's own store ([belongs].own) with the ones a Set changed while its veto
// and Sink ran.
//
// All in the hold of s.mu that stores them ([Server.tellLocked]): the change
// states the values it was from and to ([contract.Change].Values) and is queued,
// and the data version advances once for the list — a quieter attribute's change
// too, as matter.js advances the version at the commit for every noted property
// (Datasource.ts:1662-1673 at 2fc8945be). So whoever tells the change, on
// whatever goroutine, does it in the order of the stores and under the new
// version. A server with a [Source] states no old value: the Source may be what
// answered the attribute until now, and the stored value then is not the one
// replaced.
//
// A changes-omitted attribute ("C") is told to the change listeners and not to
// the report listeners: matter.js leaves the suppressed names out of the
// broadcast (ServerBehaviorBacking.ts:167-172 at 2fc8945be). A change of a
// quieter attribute goes to the change listeners and to the report listeners
// when its throttle emits ([Server.quietReport]), or at once or not at all where
// the server decides it itself ([changetx.Quiet]); every other change is
// reported with it.
//
// With at, stores were judged against the state of that generation
// ([Server.gen]): when a change was stored since, nothing is stored and
// stale is true, and the caller judges them again. nil stores
// unconditionally.
//
// keep, when not nil, runs once the values are stored and the change is
// queued, in the same hold of s.mu. It runs under s.mu and must not call the
// server. No listener reads the server between the store and it: MatterRead
// takes the same lock. A stale store runs nothing.
//
// ctx is the change's — the controller write's, or the host call's as
// entered — and the listeners are told under it, whichever goroutine tells
// them; a quieter attribute's deferred report goes out under it too.
func (s *Server) storeWith(ctx context.Context, origin contract.Origin, stores map[datatype.AttributeID]any, to belongs, at *uint64, keep func()) (all []datatype.AttributeID, stale bool) {
	s.mu.Lock()
	if at != nil && *at != s.gen {
		s.mu.Unlock()
		return nil, true
	}
	c := s.storeLocked(ctx, origin, stores)
	var st *cluster.Storing
	if len(c.changed) > 0 {
		s.gen++
	}
	all = c.changed
	if to.own != nil && len(to.own.changed) > 0 {
		all = slices.Compact(slices.Sorted(slices.Values(slices.Concat(c.changed, to.own.changed))))
	}
	if len(all) > 0 {
		st = s.tellLocked(to, c.changed, c.tell)
	}
	if keep != nil {
		keep()
	}
	s.mu.Unlock()
	if to.own == nil && to.add == nil && s.storedForTests != nil {
		s.storedForTests()
	}
	if st != nil {
		st.Unlock()
	}
	if all == nil {
		all = []datatype.AttributeID{}
	}
	return all, false
}

// storedChange is what one store changed, as its listeners are told it.
type storedChange struct {
	ctx    context.Context //nolint:containedctx // the change's, until it is told
	origin contract.Origin
	// changed are the attributes, plain the ones reported with the change;
	// both ascending, as values are.
	changed, plain []datatype.AttributeID
	values         []contract.AttributeValue
	quiets         []quietChange
}

// quietChange is a quieter attribute's step for its throttle.
type quietChange struct {
	id              datatype.AttributeID
	q               *cluster.Quieter
	wasNull, isNull bool
}

// storeLocked stores the values of stores that differ from the held ones, a
// list as a copy of the caller's ([ownList]); the caller holds s.mu.
func (s *Server) storeLocked(ctx context.Context, origin contract.Origin, stores map[datatype.AttributeID]any) *storedChange {
	c := &storedChange{ctx: ctx, origin: origin}
	for id, v := range stores {
		old, ok := s.values[id]
		if ok && reflect.DeepEqual(old, v) {
			continue
		}
		v = ownList(v)
		s.values[id] = v
		c.changed = append(c.changed, id)
		c.values = append(c.values, s.changeOf(id, v, old, ok))
		if qa := s.quiet[id]; qa != nil && s.reportsQuiet != nil {
			if s.reportsQuiet(origin, id, old, v) {
				c.plain = append(c.plain, id)
			}
			continue
		} else if qa != nil {
			c.quiets = append(c.quiets, quietChange{id, qa.q, !ok || old == nil, v == nil})
			qa.null, qa.origin, qa.computed = v == nil, origin, false
			continue
		}
		if a := s.def.Attribute(id); a != nil && a.Quality.ChangesOmitted {
			continue
		}
		c.plain = append(c.plain, id)
	}
	slices.Sort(c.changed)
	slices.Sort(c.plain)
	slices.SortFunc(c.values, func(a, b contract.AttributeValue) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(c.quiets, func(a, b quietChange) int { return cmp.Compare(a.id, b.id) })
	return c
}

// tell queues the change in st, and the steps of its throttles behind it.
func (c *storedChange) tell(st *cluster.Storing) {
	if len(c.changed) == 0 {
		return
	}
	if len(c.plain) == len(c.changed) {
		st.NotifyValues(c.ctx, c.origin, c.values)
		return
	}
	st.ChangedValues(c.ctx, c.origin, c.values)
	st.ReportFrom(c.ctx, c.origin, c.plain...)
	for _, qc := range c.quiets {
		st.Then(func() { qc.q.Changed(c.ctx, qc.wasNull, qc.isNull) })
	}
}

// tellLocked makes a change of changed known, in the hold of s.mu that made it:
// it advances the data version and queues what tell puts into the hold. Both
// belong to the open commit, when there is one, and else to what to names: they
// wait for it, and the version advances once for all of it, before any of it is
// told. A change without attributes of its own (changed empty) advances nothing,
// but for the write whose store it is, which advances the version for what its
// commit collected.
//
// The caller ends the returned hold after it released s.mu; it is nil when the
// telling was handed to a server that keeps the order itself.
func (s *Server) tellLocked(to belongs, changed []datatype.AttributeID, tell func(st *cluster.Storing)) *cluster.Storing {
	w, tx, add := to.own, to.tx, to.add
	if s.commit != nil {
		w = s.commit
		w.changed = append(w.changed, changed...)
	}
	if !tx.Collects(&s.changes) {
		tx = nil
	}
	if w != nil {
		tx, add = w.entries, nil
		if w.to != nil {
			add = func(tell func()) { w.notifies = append(w.notifies, tell) }
		}
	}
	switch {
	case s.commit != nil:
	case w != nil:
		s.bump()
	case len(changed) == 0:
	case tx != nil:
		tx.Before(s, s.bump)
	default:
		s.bump()
	}
	if add != nil {
		add(func() {
			st := changetx.Handed(&s.changes)
			tell(st)
			st.Unlock()
		})
		return nil
	}
	var st *cluster.Storing
	if tx != nil {
		st = tx.Locked(&s.mu)
	} else {
		st = s.changes.Locked(&s.mu)
	}
	tell(st)
	return st
}

// ownList is v, a list as a copy: what a host handed over it may edit
// afterwards, and the server hands the stored value to listeners and to reads on
// other goroutines. What the entries point to stays shared.
func ownList(v any) any {
	switch v.(type) {
	case nil, bool, string, uint8, uint16, uint32, uint64, int8, int16, int32, int64, float32, float64:
		return v
	}
	list := reflect.ValueOf(v)
	if list.Kind() != reflect.Slice || list.Len() == 0 {
		return v
	}
	return reflect.AppendSlice(reflect.MakeSlice(list.Type(), 0, list.Len()), list).Interface()
}

// changeOf is the change of the attribute id to v as the server states it,
// old and held what it stored before: without the old value when a [Source]
// may have answered the attribute.
func (s *Server) changeOf(id datatype.AttributeID, v, old any, held bool) contract.AttributeValue {
	if !held || s.source != nil {
		return contract.AttributeValue{ID: id, New: v}
	}
	return contract.AttributeValue{ID: id, New: v, Old: old, HasOld: true}
}

// Handle implements [CommandRegistrar]: fn handles the request command
// cmdID, replacing the handler construction was given
// ([Config.Handlers]) or implementing a command without one; nil
// restores the handler construction was given (none for a command that
// had none). A command the instance does not accept is refused with
// [ErrNotAccepted]. A mandatory command's handler belongs in
// [Config.Handlers]: construction refuses a server without it
// ([ErrMissingHandler]). A handler for a command that had none belongs
// before the server is mounted: it changes AcceptedCommandList and
// GeneratedCommandList, and a change made later advances no data version
// and reaches no subscriber.
func (s *Server) Handle(cmdID datatype.CommandID, fn CommandHandler) error {
	if !s.Elements.Accepts(cmdID) {
		return notAccepted(s.Elements, cmdID)
	}
	s.mu.Lock()
	if fn == nil {
		fn = s.own[cmdID]
	}
	s.handlers[cmdID] = fn
	s.mu.Unlock()
	return nil
}

// CommandImplementationReporter is the capability of a cluster server to
// say which of its accepted commands it implements: [Server] has it, and
// a server that wraps one forwards it. The device-type validator reads
// UnimplementedMandatoryCommands (endpoint.ClusterShape's
// UnimplementedCommands), spectest.CheckServer reads Handles. A server
// without it is taken to implement every command it accepts — as a
// hand-written server does — so a wrapper that drops it hides a mandatory
// stub from the validator.
type CommandImplementationReporter interface {
	// Handles reports whether an accepted command has a handler.
	Handles(cmdID datatype.CommandID) bool
	// UnimplementedMandatoryCommands returns the mandatory request
	// commands still without a handler.
	UnimplementedMandatoryCommands() []datatype.CommandID
}

// Handles reports whether an accepted command has a handler.
func (s *Server) Handles(cmdID datatype.CommandID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Elements.Accepts(cmdID) && s.handlers[cmdID] != nil
}

// unimplementedLocked reports whether the accepted command cmdID has no
// handler — a mandatory stub ([Config.Unimplemented]) or an
// optional command nobody implemented: either stays out of the command
// lists until [Server.Handle] registers it, as matter.js lists the
// commands a behavior implements
// (packages/node/src/behavior/cluster/ValidatedElements.ts:341-343,
// behavior/internal/ServerBehaviorBacking.ts:126-140 at 2fc8945be).
func (s *Server) unimplementedLocked(cmdID datatype.CommandID) bool {
	return s.handlers[cmdID] == nil
}

// UnimplementedMandatoryCommands returns the request commands the
// conformance requires for the feature selection that are still the
// generated behavior's unimplemented stub ([Config.Unimplemented]):
// matter.js's "Throws unimplemented exception" — a warning, and the
// command left out of AcceptedCommandList, or under strict validation a
// fatal ClusterImplementationError
// (packages/node/src/behavior/cluster/ValidatedElements.ts:357-372 at
// 2fc8945be, #validateRequiredCommands). The device-type validator reports
// each as a violation of the endpoint (endpoint.ViolationUnimplemented).
func (s *Server) UnimplementedMandatoryCommands() []datatype.CommandID {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []datatype.CommandID
	for _, id := range s.stubs {
		if slices.Contains(s.required, id) && s.handlers[id] == nil {
			out = append(out, id)
		}
	}
	return out
}

// Accepts reports whether the server accepts the request command: the
// instance accepts it and it has a handler.
func (s *Server) Accepts(cmdID datatype.CommandID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Elements.Accepts(cmdID) && !s.unimplementedLocked(cmdID)
}

// MatterDescribe implements [contract.ClusterServer]: the instance's
// description ([Elements.MatterDescribe]) with the accepted commands that
// have a handler (ServerBehaviorBacking.ts:126-139 at 2fc8945be lists the
// implemented commands only) and the responses of those
// (ServerBehaviorBacking.ts:133-136, :140 at 2fc8945be). A command a host
// installs a handler for later ([Server.Handle]) is listed from then on.
func (s *Server) MatterDescribe() contract.ClusterDescription {
	d := s.Elements.MatterDescribe()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.ContainsFunc(d.AcceptedCommands, s.unimplementedLocked) {
		return d
	}
	d.AcceptedCommands = slices.DeleteFunc(slices.Clone(d.AcceptedCommands), s.unimplementedLocked)
	generated := []datatype.CommandID{}
	for _, id := range d.AcceptedCommands {
		if r := s.def.ResponseOf(s.def.Command(id, spec.Request)); r != nil && !slices.Contains(generated, r.ID) {
			generated = append(generated, r.ID)
		}
	}
	slices.Sort(generated) // ascending, as the instance lists it
	d.GeneratedCommands = generated
	return d
}

// MatterInvoke implements [contract.ClusterServer]: an accepted command
// goes to its handler; one not accepted, or accepted without a handler,
// is UNSUPPORTED_COMMAND. The request's types and constraints are the
// decoder's to refuse, before the server runs, and its model check is the
// endpoint dispatcher's ([CheckRequest]), run before it calls
// MatterInvoke, as is the check of the response it answers
// ([CheckResponse]); a direct call is a local one and is validated by
// neither.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return s.dispatch(ctx, cmdID, fields)
}

// dispatch runs the handler of an admitted request ([Server.MatterInvoke]).
func (s *Server) dispatch(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	s.mu.Lock()
	fn := s.handlers[cmdID]
	s.mu.Unlock()
	if !s.Elements.Accepts(cmdID) || fn == nil {
		return nil, im.UnsupportedCommandf("%s: command 0x%02X is not supported", s.def.Name, cmdID)
	}
	return fn(ctx, fields)
}

// SetMatterEventEmitter implements [contract.EventReceiver]; nil withdraws
// the emitter: [Server.EmitEvent] answers ErrNotMounted after it, and
// [SelfHeld.Emit] drops the event.
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.mu.Lock()
	s.emitter = emitter
	s.mu.Unlock()
}

// SetEndpoint implements [contract.EndpointReceiver]: the endpoint the
// server is mounted on, which [Server.EmitEvent] emits on. The bridge
// calls it when it mounts the server.
func (s *Server) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint, s.mounted = endpoint, true
	s.mu.Unlock()
}

// EmitEvent emits eventID with data on the endpoint the server is mounted
// on, with the priority the definition gives it. An event outside
// EventList, and data that carries what the definition does not state, is an
// error ([Elements.CheckEvent]), and so is one while the server
// is not in the topology ([ErrNotMounted]): before it knows its endpoint
// ([Server.SetEndpoint]) — it is never emitted on endpoint 0 in its place
// — and while it has no emitter: before mounting, or after the bridge
// withdrew it from a server that left the topology
// (SetMatterEventEmitter(nil)).
//
// ctx is the host's: the call enters it as every host call that changes
// module state does (internal/hostcall.Enter) — its cancellation and
// deadline stripped, every module request value masked, so a context a
// listener or a handler received and handed back makes the call no
// controller's. The call is not abortable: a cancelled ctx changes
// nothing. The event emitter — the event log and every event observer
// behind it — sees the entered context.
func (s *Server) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	if err := s.CheckEvent(eventID, data); err != nil {
		return err
	}
	s.mu.Lock()
	emitter, endpoint, mounted := s.emitter, s.endpoint, s.mounted
	s.mu.Unlock()
	if !mounted || emitter == nil {
		return fmt.Errorf("%w: %s event 0x%02X", ErrNotMounted, s.def.Name, eventID)
	}
	emitter.MatterEmitEvent(hostcall.Enter(ctx), endpoint, s.def.ID, eventID, data, s.EventPriority(eventID))
	return nil
}

// emitOn emits eventID on endpoint with the priority the definition gives
// it. An event outside EventList is an error ([ErrNotEmitted]); without
// an emitter the event is dropped. It is [SelfHeld.Emit]'s
// ([EventEmitting]); ctx is the emitting work's, handed to the emitter.
func (s *Server) emitOn(ctx context.Context, endpoint datatype.EndpointNumber, eventID datatype.EventID, data any) error {
	if err := s.CheckEvent(eventID, data); err != nil {
		return err
	}
	s.mu.Lock()
	emitter := s.emitter
	s.mu.Unlock()
	if emitter != nil {
		emitter.MatterEmitEvent(ctx, endpoint, s.def.ID, eventID, data, s.EventPriority(eventID))
	}
	return nil
}
