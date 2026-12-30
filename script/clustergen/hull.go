// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"fmt"
	"strings"
)

// The typed server ("the hull"): server_gen.go beside each definition
// declares State, Patch and Server, a typed view of any
// contract.ClusterServer of the cluster that adds no behavior, with
// Record<Event> per event. The runtime half is cluster/specserver/typed.go
// and cluster/specserver/wrapper.go.
//
// Server.Set takes a Patch: the fields set, the others left. Mirrors
// matter.js packages/node/src/endpoint/Endpoint.ts:260-266 at 2fc8945be
// (`set`, a
// patch of the behaviors' state applied in one transaction, an error
// leaving no change): specserver.Server.SetAttributes checks every value before
// it stores any.
//
// Server.OnChanged reports a change with the state and the change (the
// changed attribute ids and the origin). Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:302 (Events, the
// per-attribute `$Changed` observables emitted after a change commits) and
// :1702-1708 (each emitted with the new value, the old one and the session
// that made the change) at 2fc8945be, delivered through the server's
// contract.AttributeChangeNotifier or contract.ChangeNotifier.
// Server.OnChangedAsync queues the same call on the device's goroutine.
//
// Server.OnWrite installs a veto on a controller's write, called after the
// definition's checks, the server's own rule and the comparison with the
// held value, and before the store, an error refusing the write; a write
// of the held value never reaches it.
// Mirrors matter.js packages/node/src/behavior/state/managed/Datasource.ts:1381-1418
// (preCommit, which emits `$Changing` with the new and old value before a
// change commits; only for a returned change, :1405-1408, and a deep-equal
// value is none, :1615-1617, at 2fc8945be) and
// packages/general/src/transaction/Participant.ts:16-23
// (a preCommit failure rolls the transaction back). matter.js fires
// `$Changing` for every change in the transaction; the hull vetoes the
// controller's writes, specserver.Server.MatterWrite — a host's own Set is the
// host's decision.
//
// Server.Handle<Command> registers a typed handler for a request command.
// Mirrors matter.js packages/node/src/devices/on-off-light.ts:48-100 at
// 2fc8945be (OnOffServer and the other requirement behaviors a device type
// names, which an application extends to override a command method with the
// command's typed request and response).

// hullField is one attribute field of State and Patch.
type hullField struct {
	a        *element
	goName   string
	goType   string // the State type, a nullable one a pointer
	base     string // the attribute's Go type
	nullable bool
	// list is the entry type of a list of a generated struct, which the
	// patch stores as its spec.List; empty otherwise.
	list string
}

// patchType is the type of f's Patch field behind its pointer: the
// attribute's type, a spec.Nullable of it for a nullable attribute.
func (f hullField) patchType() string {
	if f.nullable {
		return "spec.Nullable[" + f.base + "]"
	}
	return f.base
}

// hullOmitted is an attribute the hull's State leaves out.
type hullOmitted struct {
	a   *element
	why string
}

// hullAttributes splits the definition's attributes into the State's
// fields and the ones it cannot express.
func (g *generator) hullAttributes() ([]hullField, []hullOmitted) {
	attrs := g.attributes()
	fields := make([]hullField, 0, len(attrs))
	var omitted []hullOmitted
	for _, a := range attrs {
		v := &a.Effective.value
		t := g.attrType[a.ID]
		switch {
		case v.Access != nil && v.Access.Fabric == "F":
			omitted = append(omitted, hullOmitted{a, "fabric-scoped: specserver.New refuses to serve it"})
			continue
		case untyped(t):
			omitted = append(omitted, hullOmitted{a, "its type is one the generator maps to any"})
			continue
		}
		f := hullField{a: a, goName: exportName(a.Name), base: t.goType, goType: t.goType, nullable: v.Quality["nullable"]}
		if t.kind == kindList && t.elem != nil && t.elem.t.kind == kindStruct {
			f.list = t.elem.t.goType
		}
		if f.nullable {
			f.goType = "*" + t.goType
		}
		fields = append(fields, f)
	}
	return fields, omitted
}

// untyped reports whether t is, or is a list of, a value the generator
// maps to any.
func untyped(t typeInfo) bool {
	switch t.kind {
	case kindAny:
		return true
	case kindList:
		return untyped(t.elem.t)
	default:
		return false
	}
}

// hullCommand is one request command's typed handler.
type hullCommand struct {
	method, cmdID, request, response string
	note                             string // as cluster.note
}

// hullCommands are the request commands with their typed request and
// response types; a command answered by status alone responds struct{}.
// The response is named as spec.Cluster.responseOf names it
// (cluster/specserver/instance.go).
func (g *generator) hullCommands() []hullCommand {
	var out []hullCommand
	for i, cmd := range g.c.Commands {
		e := cmd.Effective
		if e.Direction != "request" {
			continue
		}
		// The method name is unique as the Cmd constant source() claims is.
		hc := hullCommand{method: "Handle" + exportName(cmd.Name), cmdID: "Cmd" + exportName(cmd.Name), request: g.payloads[i].goName, response: "struct{}", note: cmd.note}
		if e.Response != "" && e.Response != "status" {
			for _, p := range g.payloads {
				if p.response != nil && p.response.Name == e.Response {
					hc.response = p.goName
					break
				}
			}
			// A named response no payload answers fails the generation
			// ([renderError]) rather than typing the handler as answering
			// by status alone.
			if hc.response == "struct{}" {
				panic(renderError{fmt.Errorf("command %s: response %q is no response payload of the cluster", cmd.Name, e.Response)})
			}
		}
		out = append(out, hc)
	}
	return out
}

// server renders server_gen.go.
//
//nolint:funlen // a template: the sections of the generated file in order
func (g *generator) server() ([]byte, error) {
	fields, omitted := g.hullAttributes()
	cmds := g.hullCommands()
	events := g.hullEvents()
	c := g.c
	if g.definitionOnly {
		return g.stateOnly(fields, omitted)
	}
	w := &writer{}
	w.WriteString(g.v.header(ports[c.Name].chip))
	w.p("package %s", g.pkg)
	w.p("")
	w.p("import (")
	w.p("\t\"context\"")
	w.p("\t\"errors\"")
	w.p("\t\"fmt\"")
	w.p("")
	w.p("\t\"thingfabric.dev/go-fabric/cluster/spec\"")
	w.p("\t\"thingfabric.dev/go-fabric/cluster/specserver\"")
	w.p("\t\"thingfabric.dev/go-fabric/contract\"")
	w.p("\t\"thingfabric.dev/go-fabric/internal/wrapseam\"")
	for _, imp := range hostImports(c.Name) {
		w.p("\t%q", imp)
	}
	w.p(")")
	w.p("")

	g.stateTypes(w, fields, omitted)

	w.p("// Server is the typed %s server over the cluster's server — the", c.Name)
	w.p("// generated specserver.Server or a self-held one (Underlying) — with a typed")
	w.p("// state, typed change reports, a write veto, typed command handlers and")
	w.p("// typed events. It adds no behavior: each method reaches the server's")
	w.p("// own. It is not a contract.ClusterServer: mount the underlying server,")
	w.p("// not this one. A device hands it out — the typed accessor of the")
	w.p("// cluster on its device type, device.ServerOf on any device — bound to")
	w.p("// the server the device mounts for the cluster.")
	w.p("type Server struct{ specserver.Wrapper }")
	w.p("")
	w.p("// ClusterID implements specserver.Typed: the cluster the typed server types.")
	w.p("func (*Server) ClusterID() datatype.ClusterID { return ClusterID }")
	w.p("")
	w.p("// Set applies p through the server's SetAttributes: every value is")
	w.p("// checked, and all of them are stored or none; specserver.ErrNotSettable for")
	w.p("// a server without one. ctx is the host's: the server enters it as every")
	w.p("// host call that changes module state does — its cancellation and")
	w.p("// deadline stripped, every module request value masked — so a context")
	w.p("// an observer or a handler received makes the Set no controller's. The")
	w.p("// change's observers see the entered context. A Set is not abortable:")
	w.p("// a cancelled ctx changes nothing.")
	w.p("func (s *Server) Set(ctx context.Context, p Patch) error {")
	w.p("\treturn specserver.SetPatch(ctx, s.Underlying(), p)")
	w.p("}")
	w.p("")
	w.p("// Get returns the state, each attribute as the server reads it. A")
	w.p("// specserver.Source the server reads is asked under ctx, with its")
	w.p("// cancellation and the internal subject.")
	w.p("func (s *Server) Get(ctx context.Context) State {")
	w.p("\treturn specserver.StateOf[State](ctx, s.Underlying())")
	w.p("}")
	w.p("")
	w.p("// OnChanged calls fn with the context of the change, the state and the")
	w.p("// change — the attributes that changed and its origin (contract.Origin)")
	w.p("// — after each change the server reports, inline: on the goroutine that")
	w.p("// made the change, before the write, command or Set that made it")
	w.p("// returns. ctx is a controller request's without its cancellation for a")
	w.p("// change a request made, the host's as entered for a Set, and the")
	w.p("// arming request's values or the run's for a timer's change")
	w.p("// (contract.AttributeChangeNotifier); it is never nil. It returns the")
	w.p("// unsubscribe function.")
	w.p("func (s *Server) OnChanged(fn func(ctx context.Context, state State, change contract.Change)) (unsubscribe func()) {")
	w.p("\treturn specserver.OnChanged(s.Underlying(), fn)")
	w.p("}")
	w.p("")
	w.p("// MarkChanged reports attributes the host computes on read (served from")
	w.p("// a specserver.Source, so no Set sees them change): the data version advances")
	w.p("// and the change is reported (specserver.Server.MarkChanged, which refuses an")
	w.p("// empty list, an attribute not served and a changes-omitted or quieter")
	w.p("// one); specserver.ErrNoMarkChanged for a server that is no specserver.ChangeMarker.")
	w.p("// ctx is the host's, entered as Set enters it.")
	w.p("func (s *Server) MarkChanged(ctx context.Context, attrIDs ...datatype.AttributeID) error {")
	w.p("\treturn specserver.MarkChanged(ctx, s.Underlying(), attrIDs...)")
	w.p("}")
	w.p("")
	w.p("// OnChangedAsync is OnChanged with fn queued: the context, the state and")
	w.p("// the change are taken when the server reports it — the context without")
	w.p("// its cancellation — and fn runs later on the")
	w.p("// device's goroutine, one call after the other. A typed server outside")
	w.p("// a device's accessors — a declaration's hook — has no queue and")
	w.p("// delivers nothing, as a device not added delivers nothing. It returns")
	w.p("// the unsubscribe function.")
	w.p("func (s *Server) OnChangedAsync(fn func(ctx context.Context, state State, change contract.Change)) (unsubscribe func()) {")
	w.p("\treturn specserver.OnChangedAsync(s.Wrapper, fn)")
	w.p("}")
	w.p("")
	w.p("// OnWrite installs fn as the host's veto of a controller's write")
	w.p("// (specserver.Server.SetBeforeWrite): next is the state with the written")
	w.p("// value in place, attrID the attribute written. It runs behind the")
	w.p("// server's own rules and its comparison with the held value, so a")
	w.p("// write of the held value never reaches it. An error refuses the")
	w.p("// write — with the IM status it carries, FAILURE otherwise — and nothing")
	w.p("// is stored. nil removes the veto, never the server's own rule;")
	w.p("// specserver.ErrNoWriteVeto for a server that takes none. Declare.OnWrite is")
	w.p("// the veto at construction; this setter changes it at run time.")
	w.p("func (s *Server) OnWrite(fn func(ctx context.Context, next State, attrID datatype.AttributeID) error) error {")
	w.p("\treturn specserver.OnWrite(s.Underlying(), fn)")
	w.p("}")
	for _, hc := range cmds {
		w.p("")
		w.p("// %s registers fn for the %s command (specserver.CommandRegistrar); nil", hc.method, strings.TrimPrefix(hc.cmdID, "Cmd"))
		w.p("// hands the command back to the server — the generated server restores")
		w.p("// the handler it was built with, a self-held one its own logic;")
		w.p("// specserver.ErrNoHandlers for a server that takes none. Declare.%s is", hc.method)
		w.p("// the handler at construction; this setter changes it at run time.")
		if hc.note != "" {
			w.p("// The command is of %s: a server of another version never calls fn.", hc.note)
		}
		w.p("func (s *Server) %s(fn func(ctx context.Context, req %s) (%s, error)) error {", hc.method, hc.request, hc.response)
		w.p("\treturn specserver.Handle(s.Underlying(), %s, fn)", hc.cmdID)
		w.p("}")
	}
	for _, he := range events {
		name := strings.TrimPrefix(he.eventID, "Event")
		w.p("")
		w.p("// %s records the %s event on the endpoint the server is mounted", he.record, name)
		w.p("// on, through its EmitEvent (specserver.EmitEvent):")
		w.p("// specserver.ErrNotMounted before the server knows its endpoint,")
		w.p("// specserver.ErrNoEvents for a server without EmitEvent. ctx is the")
		w.p("// host's, entered as Set enters it; the event log and the event's")
		w.p("// observers see the entered context.")
		if he.note != "" {
			w.p("// The event is of %s: specserver.ErrNotEmitted on a server of another", he.note)
			w.p("// version.")
		}
		w.p("func (s *Server) %s(ctx context.Context, data %s) error {", he.record, he.payload)
		w.p("\treturn specserver.EmitEvent(ctx, s.Underlying(), %s, data)", he.eventID)
		w.p("}")
	}
	g.hostInterface(w)
	w.p("")
	g.declaration(w, cmds)

	out, err := formatGo(w.Bytes(), g.aliasImports()...)
	if err != nil {
		return nil, fmt.Errorf("gofmt server: %w\n%s", err, w.String())
	}
	return out, nil
}

// stateTypes renders State and Patch with their value conversions —
// the part of server_gen.go a definition-only cluster's state_gen.go
// holds too.
func (g *generator) stateTypes(w *writer, fields []hullField, omitted []hullOmitted) {
	c := g.c
	w.p("// State is the typed state of the %s cluster: one field per attribute", c.Name)
	w.p("// of [Definition], a nullable one a pointer (nil for null), a list a")
	if g.definitionOnly {
		w.p("// slice. [StateFrom] fills it from a peer's values; an attribute the")
		w.p("// values do not hold stays at its zero value.")
	} else {
		w.p("// slice. [Server.Get] fills it from the stored values; an attribute the")
		w.p("// server does not serve stays at its zero value.")
	}
	if len(omitted) > 0 {
		w.p("//")
		if g.definitionOnly {
			w.p("// Not in State, and read only untyped:")
		} else {
			w.p("// Not in State, and set only untyped (specserver.Server.Set):")
		}
		for _, o := range omitted {
			w.p("//   - %s (0x%04X): %s.", o.a.Name, o.a.ID, o.why)
		}
	}
	w.p("type State struct {")
	for _, f := range fields {
		w.p("\t%s %s // attribute 0x%04X: %s", f.goName, f.goType, f.a.ID, joined(describe(&f.a.Effective.value, confText(f.a.Effective.Conformance)), f.a.note))
	}
	w.p("}")
	w.p("")
	g.stateClone(w, fields)

	w.p("// Patch is a change to the %s state: each non-nil field is set, the", c.Name)
	w.p("// others are left as they are.")
	for _, f := range fields {
		if f.nullable {
			w.p("// A nullable attribute's field is a spec.Nullable: spec.NullOf sets the")
			w.p("// attribute to null, spec.ValueOf to a value.")
			break
		}
	}
	w.p("type Patch struct {")
	for _, f := range fields {
		w.p("\t%s *%s // attribute %s", f.goName, f.patchType(), joined(fmt.Sprintf("0x%04X", f.a.ID), f.a.note))
	}
	w.p("}")
	w.p("")
	g.stateValues(w, fields)
	g.patchValues(w, fields)
}

// stateClone renders State.Clone, on every State whatever its fields
// hold, so a server copies its state by one call that stays deep when a
// snapshot adds a list: each list, octet string, nullable attribute's
// pointer and nested struct of the copy is its own, through the
// structs' generated Clone.
func (g *generator) stateClone(w *writer, fields []hullField) {
	w.p("// Clone returns a deep copy of st: every list, octet string, nullable")
	w.p("// attribute and nested struct of the copy is its own, so a change to")
	w.p("// the copy does not reach st.")
	w.p("func (st State) Clone() State {")
	w.p("\tc := st")
	for _, f := range fields {
		t := g.attrType[f.a.ID]
		switch {
		case f.nullable:
			w.p("\tc.%s = %s", f.goName, pointerCloneExpr(f.base, t, false, "st."+f.goName))
		case typeNeedsClone(t, map[*dataInfo]bool{}):
			w.p("\tc.%s = %s", f.goName, valueCloneExpr(t, false, "st."+f.goName))
		}
	}
	w.p("\treturn c")
	w.p("}")
	w.p("")
}

// stateOnly renders state_gen.go, the typed state of a definition-only
// cluster (the definitionOnly list): State, Patch and StateFrom — what a
// controller reads and writes the cluster typed through — and no Server,
// or Declare, since a hand-written server of this module serves the
// cluster (ADR 0013, amendment of 2026-10-25).
func (g *generator) stateOnly(fields []hullField, omitted []hullOmitted) ([]byte, error) {
	if ps := ports[g.c.Name]; len(ps.ports) > 0 || len(ps.types) > 0 || len(ps.imports) > 0 {
		return nil, fmt.Errorf("definition-only cluster %s has declared ports", g.c.Name)
	}
	if _, ok := hosts[g.c.Name]; ok {
		return nil, fmt.Errorf("definition-only cluster %s has a Host", g.c.Name)
	}
	w := &writer{}
	w.WriteString(g.v.header(""))
	w.p("package %s", g.pkg)
	w.p("")
	w.p("import \"thingfabric.dev/go-fabric/cluster/spec\"")
	w.p("")
	g.stateTypes(w, fields, omitted)
	out, err := formatGo(w.Bytes(), g.aliasImports()...)
	if err != nil {
		return nil, fmt.Errorf("gofmt state: %w\n%s", err, w.String())
	}
	return out, nil
}

// stateTest is a definition-only cluster's TestTypedState: the Patch and
// StateFrom checks TestTypedServer runs for a cluster with a server.
func (g *generator) stateTest(w *writer) {
	w.p("")
	w.p("// TestTypedState holds Patch, State and StateFrom against each other.")
	w.p("func TestTypedState(t *testing.T) {")
	w.p("\tt.Parallel()")
	g.patchValuesTest(w)
	w.p("}")
}

// serverTest is the generated test's TestTypedServer: every method of the
// typed server once, over a server of an empty definition with the
// cluster's id, so every cluster's hull runs whatever its feature and
// handler requirements.
func (g *generator) serverTest(w *writer) { //nolint:funlen // one generated test, written top to bottom
	cmds := g.hullCommands()
	w.p("")
	w.p("// TestTypedServer drives every method of the typed server once.")
	w.p("func TestTypedServer(t *testing.T) {")
	w.p("\tt.Parallel()")
	w.p("\tif s, err := wrapseam.Of[Server](nil, nil); s != nil || err != nil {")
	w.p("\t\tt.Errorf(\"a typed server of no server: %%v, %%v\", s, err)")
	w.p("\t}")
	w.p("\tsrv, err := specserver.New(&spec.Cluster{ID: ClusterID, Name: Name, Revision: 1}, specserver.Selection{}, specserver.Config{})")
	w.p("\tif err != nil {")
	w.p("\t\tt.Fatal(err)")
	w.p("\t}")
	w.p("\ts := wrapseam.Wrap[Server](srv)")
	w.p("\tif s.Underlying() != srv || s.ClusterID() != ClusterID {")
	w.p("\t\tt.Error(\"the typed server does not hold its server\")")
	w.p("\t}")
	w.p("\t// A server of another cluster is refused, never typed as this one.")
	w.p("\tother, err := specserver.New(&spec.Cluster{ID: ClusterID ^ 1, Name: Name, Revision: 1}, specserver.Selection{}, specserver.Config{})")
	w.p("\tif err != nil {")
	w.p("\t\tt.Fatal(err)")
	w.p("\t}")
	w.p("\tif s, err := wrapseam.Of[Server](other, nil); s != nil || !errors.Is(err, specserver.ErrWrongCluster) {")
	w.p("\t\tt.Errorf(\"a server of another cluster typed: %%v, %%v\", s, err)")
	w.p("\t}")
	if _, ok := hosts[g.c.Name]; ok {
		w.p("\tif s.Host() != nil {")
		w.p("\t\tt.Error(\"the generated server has the kit server's host methods\")")
		w.p("\t}")
	}
	w.p("\tif err := s.Set(t.Context(), Patch{}); err != nil {")
	w.p("\t\tt.Error(err)")
	w.p("\t}")
	w.p("\t_ = s.Get(t.Context())")
	g.patchValuesTest(w)
	w.p("\ts.OnChanged(func(context.Context, State, contract.Change) {})()")
	w.p("\tif s.MarkChanged(t.Context()) == nil {")
	w.p("\t\tt.Error(\"MarkChanged without an attribute reported\")")
	w.p("\t}")
	w.p("\ts.OnChangedAsync(func(context.Context, State, contract.Change) { t.Error(\"OnChangedAsync without a queue delivered\") })()")
	w.p("\tif err := s.OnWrite(func(context.Context, State, datatype.AttributeID) error { return nil }); err != nil {")
	w.p("\t\tt.Error(err)")
	w.p("\t}")
	for _, hc := range cmds {
		// Not in the empty definition's AcceptedCommandList: refused
		// (specserver.ErrNotAccepted).
		w.p("\tif err := s.%s(func(context.Context, %s) (%s, error) { return %s{}, nil }); err == nil {", hc.method, hc.request, hc.response, hc.response)
		w.p("\t\tt.Error(\"%s: a command the server does not accept was registered\")", hc.method)
		w.p("\t}")
	}
	if len(g.hullEvents()) > 0 {
		w.p("\tbare := wrapseam.Wrap[Server](struct{ contract.ClusterServer }{srv}) // no EmitEvent")
	}
	for _, he := range g.hullEvents() {
		w.p("\t_ = s.%s(t.Context(), %s{}) // not in the empty definition's EventList: refused", he.record, he.payload)
		w.p("\tif err := bare.%s(t.Context(), %s{}); err != specserver.ErrNoEvents {", he.record, he.payload)
		w.p("\t\tt.Errorf(\"%s on a server without EmitEvent: %%v\", err)", he.record)
		w.p("\t}")
	}
	if len(g.c.Features) > 0 {
		w.p("\tif decl := (Declare{NoFeatures: true}).ClusterDeclaration(); !decl.HasFeatures || decl.Features != 0 {")
		w.p("\t\tt.Error(\"Declare: NoFeatures selects no feature\")")
		w.p("\t}")
		w.p("\tif decl := (Declare{NoFeatures: true, Features: 1}).ClusterDeclaration(); decl.Attach == nil || decl.Attach(srv) == nil {")
		w.p("\t\tt.Error(\"Declare: NoFeatures beside Features is not refused\")")
		w.p("\t}")
	}
	w.p("\t// The declaration: its cluster, its kit form, its veto installed.")
	w.p("\td := Declare{OnWrite: func(context.Context, State, datatype.AttributeID) error { return nil }}")
	w.p("\tdecl := d.ClusterDeclaration()")
	w.p("\tif d.ClusterID() != ClusterID || decl.Cluster != ClusterID || decl.Attach == nil {")
	w.p("\t\tt.Errorf(\"Declare: cluster %%v / %%v, attach %%v\", d.ClusterID(), decl.Cluster, decl.Attach != nil)")
	w.p("\t}")
	w.p("\tif err := decl.Attach(srv); err != nil {")
	w.p("\t\tt.Error(err)")
	w.p("\t}")
	w.p("\tif err := decl.Attach(other); !errors.Is(err, specserver.ErrWrongCluster) {")
	w.p("\t\tt.Errorf(\"Declare: hooks on a server of another cluster: %%v\", err)")
	w.p("\t}")
	for _, port := range ports[g.c.Name].ports {
		if !port.optional {
			w.p("\tvar _ %s = d.%s", port.name, port.fieldName())
		}
	}
	if len(cmds) > 0 {
		w.p("\t// Every handler declared: each is installed, and refused by the")
		w.p("\t// empty definition's AcceptedCommandList.")
		w.p("\tall := d")
		for _, hc := range cmds {
			w.p("\tall.%s = func(context.Context, %s) (%s, error) { return %s{}, nil }", hc.method, hc.request, hc.response, hc.response)
		}
		w.p("\tif decl := all.ClusterDeclaration(); len(decl.Elements.Commands) != %d || decl.Attach(srv) == nil {", len(cmds))
		w.p("\t\tt.Error(\"Declare: every handler accepted by the empty definition\")")
		w.p("\t}")
		sel := make([]string, len(cmds))
		for i, hc := range cmds {
			sel[i] = strings.TrimPrefix(hc.cmdID, "Cmd") + ": true"
		}
		w.p("\tif decl := (Declare{Commands: Commands{%s}}).ClusterDeclaration(); len(decl.Elements.Commands) != %d || decl.Elements.Commands[0] != %s {", strings.Join(sel, ", "), len(cmds), cmds[0].cmdID)
		w.p("\t\tt.Error(\"Declare: an optional command not among the elements\")")
		w.p("\t}")
	}
	if evs := g.hullEvents(); len(evs) > 0 {
		sel := make([]string, len(evs))
		for i, he := range evs {
			sel[i] = strings.TrimPrefix(he.eventID, "Event") + ": true"
		}
		w.p("\tif decl := (Declare{Events: Events{%s}}).ClusterDeclaration(); len(decl.Elements.Events) != %d || decl.Elements.Events[0] != %s {", strings.Join(sel, ", "), len(evs), evs[0].eventID)
		w.p("\t\tt.Error(\"Declare: an optional event not among the elements\")")
		w.p("\t}")
	}
	w.p("}")
}

// hullEvent is one event's typed emitter, Record<Event>.
type hullEvent struct {
	record, eventID, payload string
	note                     string // as cluster.note
}

// hullEvents are the definition's events with their payload types (the
// <Event>Event structs collect declares).
func (g *generator) hullEvents() []hullEvent {
	var out []hullEvent
	for _, p := range g.payloads {
		if p.event != nil {
			n := exportName(p.event.Name)
			out = append(out, hullEvent{record: "Record" + n, eventID: "Event" + n, payload: p.goName, note: p.event.note})
		}
	}
	return out
}

// stateValues renders State.FromAttributeValues: each field from the
// value read answers for its attribute, converted to the field's type
// (spec.Assign) — written per field, as Patch.AttributeValues is, so
// specserver.StateOf walks no struct by reflection.
func (g *generator) stateValues(w *writer, fields []hullField) {
	w.p("// FromAttributeValues implements spec.StateReader: each field the value")
	w.p("// read answers for its attribute, converted to the field's type; an")
	w.p("// attribute read does not answer, or answers with a value the field")
	w.p("// cannot hold, leaves the field as it is.")
	if len(fields) == 0 {
		w.p("func (st *State) FromAttributeValues(func(attrID datatype.AttributeID) (any, bool)) {}")
		w.p("")
		g.stateFrom(w)
		return
	}
	w.p("func (st *State) FromAttributeValues(read func(attrID datatype.AttributeID) (any, bool)) {")
	for _, f := range fields {
		w.p("	if v, ok := read(Attr%s); ok {", f.goName)
		w.p("		spec.Assign(&st.%s, v)", f.goName)
		w.p("	}")
	}
	w.p("}")
	w.p("")
	g.stateFrom(w)
}

// stateFrom renders StateFrom, the controller's typed read: a peer's
// values of the cluster decoded by their definition into State through the
// FromAttributeValues above (spec.StateFrom).
func (g *generator) stateFrom(w *writer) {
	w.p("// StateFrom is the State of a peer's values of the %s cluster —", g.c.Name)
	w.p("// a controller's client image of it (client.Cluster), one cluster of a")
	w.p("// report (client.Report.Values) — each attribute decoded by")
	if g.definitionOnly {
		w.p("// values.Definition and converted to its field's type as a server's state")
		w.p("// converts a stored one (spec.StateFrom). absent lists the attributes")
	} else {
		w.p("// values.Definition and converted to its field's type as [Server.Get]")
		w.p("// converts a stored one (spec.StateFrom). absent lists the attributes")
	}
	w.p("// of State the values do not hold; their fields stay at the zero value.")
	w.p("func StateFrom(values spec.Values) (state State, absent []datatype.AttributeID) {")
	w.p("	return spec.StateFrom[State](values)")
	w.p("}")
	w.p("")
}

// patchValues renders Patch.AttributeValues: the patch as attribute
// values, a list of a generated struct as its spec.List — the stored form
// the attribute writer encodes, set where the entry type is known rather
// than discovered by reflection where the value is written.
func (g *generator) patchValues(w *writer, fields []hullField) {
	w.p("// AttributeValues implements specserver.Patch: the attributes p sets,")
	w.p("// by id, in their stored form — a list of a structure as its")
	w.p("// spec.List, the null of a nullable attribute as nil.")
	w.p("func (p Patch) AttributeValues() map[datatype.AttributeID]any {")
	w.p("	v := map[datatype.AttributeID]any{}")
	for _, f := range fields {
		val := "*p." + f.goName
		if f.nullable {
			val = "p." + f.goName + ".Value"
		}
		if f.list != "" {
			val = "spec.List[" + f.list + "](" + val + ")"
		}
		w.p("	if p.%s != nil {", f.goName)
		if f.nullable {
			w.p("		if p.%s.Null {", f.goName)
			w.p("			v[Attr%s] = nil", f.goName)
			w.p("		} else {")
			w.p("			v[Attr%s] = %s", f.goName, val)
			w.p("		}")
		} else {
			w.p("		v[Attr%s] = %s", f.goName, val)
		}
		w.p("	}")
	}
	w.p("	return v")
	w.p("}")
	w.p("")
}

// patchNullsTest renders the generated test's check that the null of
// every nullable attribute is stored as nil.
func patchNullsTest(w *writer, fields []hullField) {
	var nulls []hullField
	for _, f := range fields {
		if f.nullable {
			nulls = append(nulls, f)
		}
	}
	if len(nulls) > 0 {
		// The null of every nullable attribute: stored as nil.
		w.p("\tnulls := (Patch{")
		for _, f := range nulls {
			w.p("\t\t%s: spectest.Ptr(spec.NullOf[%s]()),", f.goName, f.base)
		}
		w.p("\t}).AttributeValues()")
		w.p("\tfor _, id := range []datatype.AttributeID{")
		for _, f := range nulls {
			w.p("\t\tAttr%s,", f.goName)
		}
		w.p("\t} {")
		w.p("\t\tif v, ok := nulls[id]; !ok || v != nil {")
		w.p("\t\t\tt.Errorf(\"the null of 0x%%04X is stored as %%v (%%v), want nil\", id, v, ok)")
		w.p("\t\t}")
		w.p("\t}")
	}
}

// patchValuesTest renders the generated test's check of
// Patch.AttributeValues: every field set gives one value each, a list of
// a structure is stored as its spec.List, and the null of a nullable
// attribute is stored as nil.
func (g *generator) patchValuesTest(w *writer) {
	fields, _ := g.hullAttributes()
	if len(fields) == 0 {
		w.p("\tif got := (Patch{}).AttributeValues(); len(got) != 0 {")
		w.p("\t\tt.Errorf(\"an empty patch sets %%v\", got)")
		w.p("\t}")
		w.p("\tif _, absent := StateFrom(nil); len(absent) != 0 {")
		w.p("\t\tt.Errorf(\"StateFrom(nil): %%v absent, want none\", absent)")
		w.p("\t}")
		return
	}
	w.p("\tfull := Patch{")
	for _, f := range fields {
		w.p("\t\t%s: new(%s),", f.goName, f.patchType())
	}
	want := len(fields)
	w.p("\t}")
	patchNullsTest(w, fields)
	w.p("\tvalues := full.AttributeValues()")
	w.p("\t// The stored values read back into a State, field by field.")
	w.p("\tvar back State")
	w.p("\tback.FromAttributeValues(func(id datatype.AttributeID) (any, bool) { v, ok := values[id]; return v, ok })")
	w.p("\t// A populated value of every attribute over the wire, decoded by the")
	w.p("\t// definition: the controller's typed read equals the State the")
	w.p("\t// device reads from the same stored values.")
	w.p("\tsample := Patch{")
	for _, f := range fields {
		sample := g.sampleType(g.attrType[f.a.ID], &f.a.Effective.value, 0)
		if f.nullable {
			sample = "spec.ValueOf(" + sample + ")"
		}
		w.p("\t\t%s: spectest.Ptr(%s),", f.goName, sample)
	}
	w.p("\t}")
	w.p("\tstored := sample.AttributeValues()")
	w.p("\tvar device State")
	w.p("\tdevice.FromAttributeValues(func(id datatype.AttributeID) (any, bool) { v, ok := stored[id]; return v, ok })")
	w.p("\tpeer, absent := StateFrom(spectest.WireValues(t, Definition(%s), stored))", versionsOf(g.v.have()[len(g.v.have())-1:]))
	w.p("\tspectest.EqualState(t, peer, device)")
	w.p("\t// Each State holds the patch it was read from, so a value")
	w.p("\t// FromAttributeValues reads but does not store fails here.")
	w.p("\tspectest.StateHoldsPatch(t, device, sample)")
	w.p("\tspectest.StateHoldsPatch(t, back, full)")
	w.p("\tif len(absent) != 0 {")
	w.p("\t\tt.Errorf(\"StateFrom: %%v absent, want none\", absent)")
	w.p("\t}")
	w.p("\tif _, absent := StateFrom(nil); len(absent) != %d {", len(fields))
	w.p("\t\tt.Errorf(\"StateFrom(nil): %%v absent, want all %d\", absent)", len(fields))
	w.p("\t}")
	w.p("\tif len(values) != %d {", want)
	w.p("\t\tt.Errorf(\"a patch of every field sets %%d values, want %d\", len(values))", want)
	w.p("\t}")
	for _, f := range fields {
		if f.list == "" {
			continue
		}
		w.p("\tif _, ok := values[Attr%s].(spec.List[%s]); !ok {", f.goName, f.list)
		w.p("\t\tt.Errorf(\"%s is stored as %%T, want its spec.List\", values[Attr%s])", f.goName, f.goName)
		w.p("\t}")
	}
}
