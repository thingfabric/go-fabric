// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package media holds the servers of the media and content clusters
// (ADR 0022): MediaPlayback, KeypadInput, ContentLauncher,
// ApplicationLauncher, ApplicationBasic, AccountLogin, AudioOutput,
// Channel, TargetNavigator, MediaInput, LowPower, WakeOnLan,
// ContentControl and ContentAppObserver. Messages, whose Messages list is
// fabric-scoped, is cluster/core's [core.Messages].
//
// matter.js has no logic for thirteen of them: each server is the
// generated behaviour, `export class MediaPlaybackServer extends
// MediaPlaybackBehavior {}` (packages/node/src/behaviors/media-playback/
// MediaPlaybackServer.ts:14 at effbe2151) and its siblings; LowPower's
// `sleep()` emits the `enterLowPowerMode` observable
// (packages/node/src/behaviors/low-power/LowPowerServer.ts:16-18). A
// matter.js application implements the commands in a subclass and changes
// the behaviour's state from them. Here each server is the generated
// definition (cluster/spec/<name>, ADR 0013) mounted by the standard
// server (ADR 0017, [specserver.New]) and a typed host port: the host
// implements the commands; the server decodes the request, calls the port
// and encodes its answer.
//
// The commands of a cluster with state get the state the attributes
// report, as a pointer the port may change — matter.js's command
// implementation writing `this.state`. A command that succeeds commits
// the change (checked against the definition, a data-version bump and a
// change report for what moved); one that fails leaves the state as it
// was, as a matter.js transaction rolls back when its command throws. A
// change the device makes on its own goes through the server's
// SetAttributes with the cluster's generated Patch, and
// is the state the next command is handed. A command's changes report
// [contract.OriginCommand], the host's [contract.OriginHostSet].
//
// A command answers the port's error as its status: a
// [contract.StatusError] (or any error that carries an IM status,
// [specserver.CarriesStatus]) with its status, any other error FAILURE. A command the cluster's
// conformance makes optional is accepted only when the port implements it
// — matter.js leaves an unimplemented command out of AcceptedCommandList
// and answers it UNSUPPORTED_COMMAND (packages/node/src/node/integration/
// ProtocolService.ts:551-556 at effbe2151); one the conformance requires and the port
// does not implement is refused at construction ([ErrNotImplemented]), as
// matter.js's ValidatedElements reports "Implementation missing"
// (packages/node/src/behavior/cluster/ValidatedElements.ts:357-371 at
// effbe2151).
//
// A list- or struct-typed attribute the definition states no default for
// has no value until the host gives one: a server whose selection serves
// such an attribute refuses construction without it ([ErrMissingState]).
package media

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// Construction errors; each error a constructor returns wraps one of these
// or one of [specserver.New]'s.
var (
	// ErrNilPort: the configuration carries no host port.
	ErrNilPort = errors.New("media: a host port is required")
	// ErrMissingState: a served list- or struct-typed attribute without a
	// definition default has no initial value.
	ErrMissingState = errors.New("media: a served attribute has no initial state")
	// ErrNotImplemented: the feature selection requires a command the port
	// does not implement.
	ErrNotImplemented = errors.New("media: the port does not implement a required command")
)

// commandStatus maps a port's error to the invoke's: an error that
// carries a status — a host's [contract.StatusError], a cluster/spec
// status error ([specserver.CarriesStatus]) — keeps it, every other error
// is FAILURE. A cluster-specific status a response command carries (its
// StatusEnum) is the response's field, not the error.
func commandStatus(err error) error {
	if err == nil || specserver.CarriesStatus(err) {
		return err
	}
	return spec.Errorf(contract.StatusFailure, "media: command answered %s: %w", contract.StatusFailure, err)
}

// request converts a command's decoded fields to the generated request
// payload: the generated decoder hands the value, a caller may hand a
// pointer.
func request[Req any](fields any) (Req, error) {
	var zero Req
	switch r := fields.(type) {
	case *Req:
		if r != nil {
			return *r, nil
		}
	case Req:
		return r, nil
	default:
		// A command without fields: its generated empty payload, or none
		// at all, stands for an empty Req.
		if emptyStruct(reflect.TypeOf(zero)) && (fields == nil || emptyStruct(reflect.TypeOf(fields))) {
			return zero, nil
		}
	}
	return zero, spec.Errorf(contract.StatusInvalidCommand, "media: command answered %s: media: fields %T, want %T", contract.StatusInvalidCommand, fields, zero)
}

// emptyStruct reports whether t is a struct without fields.
func emptyStruct(t reflect.Type) bool {
	return t != nil && t.Kind() == reflect.Struct && t.NumField() == 0
}

// handlers collects a server's command handlers before construction:
// [specserver.New] refuses a mandatory command without one.
type handlers map[datatype.CommandID]specserver.CommandHandler

// newServer is [specserver.New]; a mandatory command left without a
// handler — the port does not implement it — is [ErrNotImplemented]
// (ValidatedElements.ts:357-371 at effbe2151).
func newServer(def *spec.Cluster, opts specserver.Selection, cfg specserver.Config) (*specserver.Server, error) {
	srv, err := specserver.New(def, opts, cfg)
	if errors.Is(err, specserver.ErrMissingHandler) {
		return nil, fmt.Errorf("%w: %w", ErrNotImplemented, err)
	}
	return srv, err
}

// handle registers fn for cmdID in h: the request is decoded into Req,
// fn's error becomes the invoke's status (commandStatus) and its result
// the response payload.
func handle[Req any](h handlers, cmdID datatype.CommandID, fn func(ctx context.Context, req Req) (any, error)) {
	h[cmdID] = func(ctx context.Context, fields any) (any, error) {
		req, err := request[Req](fields)
		if err != nil {
			return nil, err
		}
		resp, err := fn(ctx, req)
		if err != nil {
			return nil, commandStatus(err)
		}
		return resp, nil
	}
}

// handleState registers fn for cmdID in h as a command of the state s:
// fn changes a copy of the state, committed when it succeeds.
func handleState[Req, S any](h handlers, s *stateful[S], cmdID datatype.CommandID, fn func(ctx context.Context, st *S, req Req) (any, error)) {
	handle(h, cmdID, func(ctx context.Context, req Req) (any, error) {
		return s.transact(ctx, func(st *S) (any, error) { return fn(ctx, st, req) })
	})
}

// statusOnly adapts a status-only command of the state S to handleState.
func statusOnly[Req, S any](fn func(ctx context.Context, st *S, req Req) error) func(ctx context.Context, st *S, req Req) (any, error) {
	return func(ctx context.Context, st *S, req Req) (any, error) { return nil, fn(ctx, st, req) }
}

// uintsOr is l, or absent when l is nil: a list of 16-bit ids or
// numbers (CatalogList, AllowedVendorList) as the server serves it.
func uintsOr[T ~uint16](l []T) any {
	if l == nil {
		return absent
	}
	return l
}

// command is one request command of a cluster: its id and whether the
// port implements it.
type command struct {
	id          datatype.CommandID
	implemented bool
}

// optionalCommands lists the commands among cmds the port implements, for
// specserver.Selection.Commands: a conformance-optional command is accepted only
// then.
func optionalCommands(cmds []command) []datatype.CommandID {
	var out []datatype.CommandID
	for _, c := range cmds {
		if c.implemented {
			out = append(out, c.id)
		}
	}
	return out
}

// checkImplemented refuses a selection that accepts a command the port
// does not implement — a mandatory one, or one the features require.
func checkImplemented(srv *specserver.Server, cmds []command) error {
	def := srv.Definition()
	for _, c := range cmds {
		if !c.implemented && srv.Accepts(c.id) {
			cmd := def.Command(c.id, spec.Request)
			return fmt.Errorf("%w: %s %s", ErrNotImplemented, def.Name, cmd.Name)
		}
	}
	return nil
}

// checkState refuses a server whose selection serves a list- or
// struct-typed attribute that has no value: the definition states no
// default for it and the host gave none.
func checkState(srv *specserver.Server) error {
	def := srv.Definition()
	for i := range def.Attributes {
		a := &def.Attributes[i]
		if !srv.Serves(a.ID) {
			continue
		}
		if a.Type.Kind != spec.KindList && a.Type.Kind != spec.KindStruct {
			continue
		}
		if _, ok := srv.Value(a.ID); !ok {
			return fmt.Errorf("%w: %s %s", ErrMissingState, def.Name, a.Name)
		}
	}
	return nil
}

// served keeps the values of the attributes srv serves. An attribute the
// state leaves unset (absent) that srv serves is refused
// ([ErrMissingState]): it would read as nothing.
func served(srv *specserver.Server, values map[datatype.AttributeID]any) (map[datatype.AttributeID]any, error) {
	out := make(map[datatype.AttributeID]any, len(values))
	for id, v := range values {
		if !srv.Serves(id) {
			continue
		}
		if v == absent {
			def := srv.Definition()
			return nil, fmt.Errorf("%w: %s %s", ErrMissingState, def.Name, def.Attribute(id).Name)
		}
		out[id] = v
	}
	return out, nil
}

// absentValue marks an attribute the state leaves unset.
type absentValue struct{}

// absent is the value of an attribute the state leaves unset: a nil list
// or struct pointer.
var absent any = absentValue{}

// listOr is l as a generated list, or absent when l is nil.
func listOr[T spec.Encodable](l []T) any {
	if l == nil {
		return absent
	}
	return spec.List[T](l)
}

// structOr is *p, or absent when p is nil.
func structOr[T any](p *T) any {
	if p == nil {
		return absent
	}
	return *p
}

// nullListOr is *p as a generated list, or nil (null) when p is nil: the
// generated State's form of a nullable list.
func nullListOr[T spec.Encodable](p *[]T) any {
	if p == nil {
		return nil
	}
	return spec.List[T](*p)
}

// The state clones are deep (R2-P6-err-1460, decision 142): a port that
// changes the copy it is handed — through a list, a pointer or a field
// nested in either — touches no committed value, and neither does a host
// that changes the copy [stateful.State] returns. A generated state is
// copied by its generated State.Clone, [AppBasicState] — the one state of
// this package's own — by its clone.

// nullOr is *p, or nil (null) when p is nil.
func nullOr[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// stateful is the command transaction of a server with state S: one
// command at a time, the port changing a copy that is committed only when
// the command succeeds. It caches no state: the state is the one the
// store holds ([stateful.State]), so every store path of the embedded
// server — SetAttributes, Set, SetAttributesFrom, SetAttributesKept, a
// [specserver.Tx] — is the state the next command is handed, and none
// passes a copy of it by (review #91, issue #768).
type stateful[S any] struct {
	srv *specserver.Server
	// values maps a state to the attribute values it reports.
	values func(S) map[datatype.AttributeID]any
	// clone copies a state so a port changing it touches no stored value.
	clone func(S) S
	// read is the state the store holds, read under the context given.
	read func(context.Context, *specserver.Server) S

	// op is the command queue: a command holds it from its copy of the
	// state through its commit, across the port call, so commands run one
	// at a time; the host never takes it. The port runs without any lock
	// of the server's, so it may call SetAttributes (ADR 0026 P6, by_design
	// BD-Matter-HostPort-OutsideTheSetterLock). The commit is stored under
	// op through a [specserver.Tx] and told when the Tx commits, after op
	// is released (reentry): an observer may call the server back from
	// the change — a host setter, or a command that takes op again. The
	// store stays in op's order; only the telling may not be, and a
	// [contract.Change] names attributes, not values.
	op sync.Mutex
}

// init commits the initial state; the server's checks apply.
func (s *stateful[S]) init(srv *specserver.Server, st S, values func(S) map[datatype.AttributeID]any, clone func(S) S, read func(context.Context, *specserver.Server) S) error {
	s.srv, s.values, s.clone, s.read = srv, values, clone, read
	vals, err := served(srv, values(st))
	if err != nil {
		return err
	}
	// no request: the constructor's initial store, before any observer.
	return srv.SetAttributes(context.Background(), specbase.Values(vals))
}

// storeState reads the generated State S from the store ([specserver.StateOf]):
// the read of a server whose state is its cluster's generated State.
func storeState[S any, P interface {
	*S
	spec.StateReader
}](ctx context.Context, srv *specserver.Server) S {
	return specserver.StateOf[S, P](ctx, srv)
}

// State returns a copy of the state the store holds: what the last
// command committed or the host set last, through whichever store path.
// The attributes are the ones one store left, read together under the
// server's lock ([specserver.StateOf]): a host set of two attributes is
// in it whole or not at all. An attribute the selection does not serve
// reads as its zero value. ctx is the read's, as the generated Get takes
// it; the store answers it without a host's I/O.
func (s *stateful[S]) State(ctx context.Context) S {
	return s.clone(s.read(ctx, s.srv))
}

// transact runs fn on a copy of the state and, when fn succeeds, commits
// the attributes it changed on the copy; a state the definition refuses
// fails the command with FAILURE. fn — the host port — runs without a lock
// of the server's: of an attribute a SetAttributes sets meanwhile, the
// command's value stands when it differs from the one fn was handed, the
// host's otherwise — also when fn assigned the value it was handed. ctx is
// the command's: the read and the commit run under it.
func (s *stateful[S]) transact(ctx context.Context, fn func(st *S) (any, error)) (any, error) {
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after op's release: see op
	s.op.Lock()
	defer s.op.Unlock()
	before := s.State(ctx)
	next := s.clone(before)
	resp, err := fn(&next)
	if err != nil {
		return nil, err
	}
	vals, err := served(s.srv, s.values(next))
	if err == nil {
		held := s.values(before)
		maps.DeleteFunc(vals, func(id datatype.AttributeID, v any) bool { return reflect.DeepEqual(v, held[id]) })
		err = tx.SetAttributes(contract.OriginCommand, specbase.Values(vals))
	}
	if err != nil {
		return nil, spec.Errorf(contract.StatusFailure, "media: command answered %s: %w", contract.StatusFailure, err)
	}
	return resp, nil
}
