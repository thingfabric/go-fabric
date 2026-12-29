// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package spectest holds the parity assertions every generated cluster
// definition, and every server built on one, is checked with: the
// definition against the matter.js snapshot it was generated from
// ([CheckDefinition]), a server's lists, globals, privileges and read-only
// writes against the definition's conformance ([CheckServer]), and the TLV
// round trip of generated payloads ([RoundTrip] & co).
//
// It is test support, on the same API-stability terms as bridge/bridgetest.
package spectest

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// Ptr returns a pointer to v: the value of an optional generated field.
func Ptr[T any](v T) *T { return &v }

var privileges = map[string]datatype.Privilege{
	"V": datatype.PrivilegeView, "P": datatype.PrivilegeProxyView, "O": datatype.PrivilegeOperate,
	"M": datatype.PrivilegeManage, "A": datatype.PrivilegeAdminister,
}

// rws and fabrics are the spec constants of the snapshot's access letters.
var (
	rws     = map[string]spec.RW{"R": spec.RWRead, "W": spec.RWWrite, "RW": spec.RWReadWrite, "R[W]": spec.RWReadOptionalWrite}
	fabrics = map[string]spec.FabricAccess{"F": spec.FabricScoped, "S": spec.FabricSensitive}
)

var qualities = []struct {
	key string
	get func(spec.Quality) bool
}{
	{"nullable", func(q spec.Quality) bool { return q.Nullable }},
	{"nonvolatile", func(q spec.Quality) bool { return q.NonVolatile }},
	{"fixed", func(q spec.Quality) bool { return q.Fixed }},
	{"scene", func(q spec.Quality) bool { return q.Scene }},
	{"reportable", func(q spec.Quality) bool { return q.Reportable }},
	{"changesOmitted", func(q spec.Quality) bool { return q.ChangesOmitted }},
	{"singleton", func(q spec.Quality) bool { return q.Singleton }},
	{"quieter", func(q spec.Quality) bool { return q.Quieter }},
	{"largeMessage", func(q spec.Quality) bool { return q.LargeMessage }},
	{"diagnostics", func(q spec.Quality) bool { return q.Diagnostics }},
	{"atomic", func(q spec.Quality) bool { return q.Atomic }},
}

// CheckDefinition holds def, the definition of the Matter version p, against
// the entry of its cluster in the snapshot of that version:
// identity, revision and base, every feature's bit, title and conformance,
// and every attribute's, command's and event's id, name, conformance,
// access, quality, constraint, priority and response — and no element either side
// lacks.
func CheckDefinition(tb testing.TB, p *schema.VersionProfile, def *spec.Cluster) {
	tb.Helper()
	checkDefinition(tb, def, paritytest.ClusterSnapshotAt(tb, p, def.ID))
}

// CheckCustomDefinition is [CheckDefinition] for a cluster outside the Matter
// model, against its entry in the snapshot file a host generated it from
// (docs/reference/custom-clusters.md); the path is relative to the directory of
// the test's package. A revision or a priority the entry does not state is to
// be unstated in def as well.
func CheckCustomDefinition(tb testing.TB, snapshot string, def *spec.Cluster) {
	tb.Helper()
	checkDefinition(tb, def, paritytest.CustomClusterSnapshot(tb, snapshot, def.ID))
}

// CheckCustomExtension is [CheckCustomDefinition] for what a vendor adds to a
// standard cluster: the elements of ext against the entry of the snapshot's
// "extensions", and none of them one of the standard cluster's in the matter.js
// snapshot.
func CheckCustomExtension(tb testing.TB, snapshot string, ext *spec.Extension) {
	tb.Helper()
	def := &spec.Cluster{ID: ext.Cluster, Name: ext.Name, Attributes: ext.Attributes, Commands: ext.Commands}
	checkDefinition(tb, def, paritytest.CustomExtensionSnapshot(tb, snapshot, ext.Cluster))
	for _, a := range paritytest.ClusterSnapshot(tb, ext.Cluster).Attributes {
		if ext.Attribute(datatype.AttributeID(a.ID)) != nil {
			tb.Errorf("%s: the standard cluster has the attribute 0x%04X", ext.Name, a.ID)
		}
	}
}

func checkDefinition(tb testing.TB, def *spec.Cluster, js *paritytest.Cluster) {
	tb.Helper()
	if def.Name != js.Name || def.Revision != js.Revision || def.Base != js.Base {
		tb.Errorf("%s: identity %s rev %d base %q, snapshot %s rev %d base %q",
			def.Name, def.Name, def.Revision, def.Base, js.Name, js.Revision, js.Base)
	}
	checkFeatures(tb, def, js)
	checkAttributes(tb, def, js)
	checkCommands(tb, def, js)
	checkEvents(tb, def, js)
}

func checkFeatures(tb testing.TB, def *spec.Cluster, js *paritytest.Cluster) {
	tb.Helper()
	if len(def.Features) != len(js.Features) {
		tb.Errorf("%s: %d features, snapshot %d", def.Name, len(def.Features), len(js.Features))
	}
	for _, f := range js.Features {
		got := def.Feature(f.Name)
		switch {
		case got == nil:
			tb.Errorf("%s: feature %s missing", def.Name, f.Name)
		case got.Bit != uint(f.Bit):
			tb.Errorf("%s: feature %s bit %d, snapshot %d", def.Name, f.Name, got.Bit, f.Bit)
		case f.Effective != nil && (got.Title != f.Effective.Title || got.Conformance.Text != text(f.Effective.Conformance)):
			tb.Errorf("%s: feature %s %q %q, snapshot %q %q", def.Name, f.Name, got.Title, got.Conformance.Text,
				f.Effective.Title, text(f.Effective.Conformance))
		}
	}
}

func checkAttributes(tb testing.TB, def *spec.Cluster, js *paritytest.Cluster) {
	tb.Helper()
	n := 0
	for _, a := range js.Attributes {
		if a.ID >= 0xFFF0 && a.ID <= 0xFFFF {
			continue
		}
		n++
		got := def.Attribute(datatype.AttributeID(a.ID))
		if got == nil || got.Name != a.Name {
			tb.Errorf("%s: attribute 0x%04X %s missing", def.Name, a.ID, a.Name)
			continue
		}
		checkEffective(tb, def.Name+"."+a.Name, a.Effective, got.Conformance, got.Access)
		if a.Effective == nil {
			continue
		}
		if got.Type.Name != a.Effective.Type {
			tb.Errorf("%s.%s: type %q, snapshot %q", def.Name, a.Name, got.Type.Name, a.Effective.Type)
		}
		if got.Constraint.Text != text(a.Effective.Constraint) {
			tb.Errorf("%s.%s: constraint %q, snapshot %q", def.Name, a.Name, got.Constraint.Text, text(a.Effective.Constraint))
		}
		for _, q := range qualities {
			if q.get(got.Quality) != a.Effective.Quality[q.key] {
				tb.Errorf("%s.%s: quality %s %t, snapshot %t", def.Name, a.Name, q.key, q.get(got.Quality), a.Effective.Quality[q.key])
			}
		}
	}
	if len(def.Attributes) != n {
		tb.Errorf("%s: %d attributes, snapshot %d", def.Name, len(def.Attributes), n)
	}
}

func checkCommands(tb testing.TB, def *spec.Cluster, js *paritytest.Cluster) {
	tb.Helper()
	if len(def.Commands) != len(js.Commands) {
		tb.Errorf("%s: %d commands, snapshot %d", def.Name, len(def.Commands), len(js.Commands))
	}
	for _, c := range js.Commands {
		dir := spec.Request
		if c.Effective != nil && c.Effective.Direction == "response" {
			dir = spec.Response
		}
		got := def.Command(datatype.CommandID(c.ID), dir)
		if got == nil || got.Name != c.Name {
			tb.Errorf("%s: command 0x%02X %s missing", def.Name, c.ID, c.Name)
			continue
		}
		checkEffective(tb, def.Name+"."+c.Name, c.Effective, got.Conformance, got.Access)
		if c.Effective != nil && got.Response != c.Effective.Response {
			tb.Errorf("%s.%s: response %q, snapshot %q", def.Name, c.Name, got.Response, c.Effective.Response)
		}
		if got.Decode == nil {
			tb.Errorf("%s.%s: no payload decoder", def.Name, c.Name)
		}
	}
}

var priorities = map[string]spec.Priority{"debug": spec.PriorityDebug, "info": spec.PriorityInfo, "critical": spec.PriorityCritical, "": spec.PriorityUnstated}

func checkEvents(tb testing.TB, def *spec.Cluster, js *paritytest.Cluster) {
	tb.Helper()
	if len(def.Events) != len(js.Events) {
		tb.Errorf("%s: %d events, snapshot %d", def.Name, len(def.Events), len(js.Events))
	}
	for _, e := range js.Events {
		got := def.Event(datatype.EventID(e.ID))
		if got == nil || got.Name != e.Name {
			tb.Errorf("%s: event 0x%02X %s missing", def.Name, e.ID, e.Name)
			continue
		}
		checkEffective(tb, def.Name+"."+e.Name, e.Effective, got.Conformance, got.Access)
		if e.Effective != nil && got.Priority != priorities[e.Effective.Priority] {
			tb.Errorf("%s.%s: priority %d, snapshot %s", def.Name, e.Name, got.Priority, e.Effective.Priority)
		}
	}
}

func text(t *paritytest.Text) string {
	if t == nil {
		return ""
	}
	return t.Text
}

func checkEffective(tb testing.TB, what string, eff *paritytest.Effective, c schema.Conformance, a spec.Access) {
	tb.Helper()
	if eff == nil {
		tb.Errorf("%s: the snapshot has no resolved layer", what)
		return
	}
	if c.Text != text(eff.Conformance) {
		tb.Errorf("%s: conformance %q, snapshot %q", what, c.Text, text(eff.Conformance))
	}
	var want spec.Access
	if eff.Access != nil {
		// A letter the tables do not know is the check's failure, not a
		// zero value that would match an unstated access.
		letter := func(kind, l string, known bool) {
			if l != "" && !known {
				tb.Errorf("%s: snapshot access %s %q is none this check knows", what, kind, l)
			}
		}
		rw, ok := rws[eff.Access.RW]
		letter("rw", eff.Access.RW, ok)
		read, ok := privileges[eff.Access.ReadPriv]
		letter("read privilege", eff.Access.ReadPriv, ok)
		write, ok := privileges[eff.Access.WritePriv]
		letter("write privilege", eff.Access.WritePriv, ok)
		fabric, ok := fabrics[eff.Access.Fabric]
		letter("fabric", eff.Access.Fabric, ok)
		want = spec.Access{RW: rw, Read: read, Write: write, Fabric: fabric, Timed: eff.Access.Timed}
	}
	if a != want {
		tb.Errorf("%s: access %+v, snapshot %+v", what, a, want)
	}
}

// Encode encodes v under an anonymous tag.
func Encode(tb testing.TB, v spec.Encodable) []byte {
	tb.Helper()
	enc := tlv.NewEncoder()
	v.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		tb.Fatalf("encode %T: %v", v, err)
	}
	return b
}

// Decode reads one element from b.
func Decode(tb testing.TB, b []byte) spec.Node {
	tb.Helper()
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		tb.Fatalf("decode % X: %v", b, err)
	}
	return n
}

// RoundTrip encodes v, decodes the bytes with dec and wants v back.
func RoundTrip[T spec.Encodable](tb testing.TB, v T, dec spec.Decoder[T]) {
	tb.Helper()
	b := Encode(tb, v)
	got, err := dec(Decode(tb, b))
	if err != nil {
		tb.Errorf("%T: decode % X: %v", v, b, err)
		return
	}
	if !reflect.DeepEqual(got, v) {
		tb.Errorf("%T: round trip\n got %+v\nwant %+v", v, got, v)
	}
}

// roundTripVia encodes v and decodes it with dec, wanting v back.
func roundTripVia(tb testing.TB, what string, dec func(spec.Node) (any, error), v spec.Encodable) {
	tb.Helper()
	if dec == nil {
		tb.Fatalf("%s: no decoder", what)
	}
	b := Encode(tb, v)
	got, err := dec(Decode(tb, b))
	if err != nil {
		tb.Errorf("%s: decode % X: %v", what, b, err)
		return
	}
	if !reflect.DeepEqual(got, v) {
		tb.Errorf("%s: round trip\n got %+v\nwant %+v", what, got, v)
	}
}

// RoundTripCommand encodes a command payload and decodes it through the
// definition's decoder for the command — the path the bridge takes for a
// request. A response payload must also name the response command.
func RoundTripCommand(tb testing.TB, def *spec.Cluster, cmdID datatype.CommandID, dir spec.Direction, v spec.Encodable) {
	tb.Helper()
	cmd := def.Command(cmdID, dir)
	if cmd == nil {
		tb.Fatalf("%s: no command 0x%02X in direction %d", def.Name, cmdID, dir)
	}
	roundTripVia(tb, def.Name+"."+cmd.Name, cmd.Decode, v)
	if dir != spec.Response {
		// A request that names its command (every generated one,
		// [spec.RequestPayload]) names this one.
		if r, ok := v.(spec.RequestPayload); ok {
			if clusterID, id := r.RequestCommand(); clusterID != def.ID || id != cmdID {
				tb.Errorf("%T names request 0x%04X/0x%02X, want 0x%04X/0x%02X", v, clusterID, id, def.ID, cmdID)
			}
		}
		return
	}
	r, ok := v.(spec.ResponsePayload)
	if !ok {
		tb.Errorf("%T is no response payload", v)
		return
	}
	if clusterID, id := r.ResponseCommand(); clusterID != def.ID || id != cmdID {
		tb.Errorf("%T names response 0x%04X/0x%02X, want 0x%04X/0x%02X", v, clusterID, id, def.ID, cmdID)
	}
}

// RoundTripEvent round-trips an event payload through the definition's
// decoder for the event, and holds the fabric it belongs to to its field.
func RoundTripEvent(tb testing.TB, def *spec.Cluster, eventID datatype.EventID, v spec.Encodable) {
	tb.Helper()
	e := def.Event(eventID)
	if e == nil {
		tb.Fatalf("%s: no event 0x%02X", def.Name, eventID)
	}
	roundTripVia(tb, def.Name+"."+e.Name, e.Decode, v)
	scope, _ := schema.EventReadScope(def.ID, eventID)
	checkEventFabric(tb, def.Name+"."+e.Name, scope.Sensitive, v)
}

// checkEventFabric holds the payload of a fabric-sensitive event to
// [contract.FabricEvent]: without it the event would have no owner and be
// read by nobody. An event every fabric reads names a fabric as data only,
// and one whose model has no fabric index (AccountLogin's LoggedOut) has no
// owner to state.
func checkEventFabric(tb testing.TB, name string, sensitive bool, v any) {
	tb.Helper()
	field := reflect.Indirect(reflect.ValueOf(v)).FieldByName("FabricIndex")
	e, implemented := v.(contract.FabricEvent)
	if implemented != (sensitive && field.IsValid()) {
		tb.Errorf("%s: fabric-sensitive %v, implements contract.FabricEvent %v", name, sensitive, implemented)
		return
	}
	if !implemented {
		return
	}
	if want, _ := field.Interface().(datatype.FabricIndex); e.EventFabric() != want || want == datatype.NoFabric {
		tb.Errorf("%s belongs to fabric %d, its field says %d", name, e.EventFabric(), want)
	}
}

// RoundTripAttribute round-trips an attribute value through the
// definition's decoder for the attribute, and for a nullable attribute
// decodes its TLV null to nil.
func RoundTripAttribute(tb testing.TB, def *spec.Cluster, attrID datatype.AttributeID, v spec.Encodable) {
	tb.Helper()
	a := def.Attribute(attrID)
	if a == nil {
		tb.Fatalf("%s: no attribute 0x%04X", def.Name, attrID)
	}
	roundTripVia(tb, def.Name+"."+a.Name, a.Decode, v)
	if a.Quality.Nullable && a.Decode != nil {
		// The null of a nullable attribute decodes to nil, not to a
		// half-filled generated value.
		if got, err := a.Decode(Decode(tb, Encode(tb, spec.NullOf[bool]()))); got != nil || err != nil {
			tb.Errorf("%s: null decodes to %v, %v; want nil", def.Name+"."+a.Name, got, err)
		}
	}
}

// CheckServer holds a server built on def with the given FeatureMap against
// def's conformance, as matter.js's ValidatedElements would: FeatureMap and
// ClusterRevision read as the selection and the definition say; every
// listed attribute, command and event is defined and allowed, every
// mandatory one listed, GeneratedCommandList the responses of the accepted
// requests, each with a handler where the server reports one; the
// privileges are matter.js's; a write to a served read-only attribute is
// UNSUPPORTED_WRITE.
func CheckServer(tb testing.TB, srv contract.ClusterServer, def *spec.Cluster, features uint32) {
	tb.Helper()
	checkServer(tb, srv, def, features, srv.MatterWrite, false)
}

// checkServer is CheckServer with the write path a read-only write takes;
// globalsListed admits the global attributes in the server's own
// AttributeList (a hand-written server lists them itself, the generated
// one leaves them to the dispatcher).
func checkServer(tb testing.TB, srv contract.ClusterServer, def *spec.Cluster, features uint32, write func(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error), globalsListed bool) {
	tb.Helper()
	if srv.MatterDescribe().ID != def.ID {
		tb.Errorf("cluster id 0x%04X, want 0x%04X", srv.MatterDescribe().ID, def.ID)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); !ok || v != features {
		tb.Errorf("%s: FeatureMap = %v (%v), want 0x%X", def.Name, v, ok, features)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); !ok || v != def.Revision {
		tb.Errorf("%s: ClusterRevision = %v (%v), want %d", def.Name, v, ok, def.Revision)
	}
	ctx := spec.Context(def, features)

	desc := srv.MatterDescribe()
	{
		attrs := desc.Attributes
		checkAttributeList(tb, def, ctx, attrs, globalsListed)
		checkWrites(tb, srv, def, attrs, write)
	}

	{
		accepted, generated := desc.AcceptedCommands, desc.GeneratedCommands
		var want []datatype.CommandID
		for ci := range def.Commands {
			c := &def.Commands[ci]
			if c.Direction != spec.Request {
				continue
			}
			has := slices.Contains(accepted, c.ID)
			checkPresence(tb, def.Name, "command", c.Name, c.Conformance.Applicability(ctx), has)
			if r := def.CommandByName(c.Response); has && r != nil && !slices.Contains(want, r.ID) {
				want = append(want, r.ID)
			}
		}
		// An accepted command is a request the definition defines.
		for _, id := range accepted {
			if def.Command(id, spec.Request) == nil {
				tb.Errorf("%s: accepted command 0x%02X is not a request the definition defines", def.Name, id)
			}
		}
		// An accepted command has an implementation: matter.js lists the
		// implemented commands only (ValidatedElements.ts:341-343,
		// ServerBehaviorBacking.ts:126-139 at 2fc8945be). Checked where the
		// server can say so ([specserver.CommandImplementationReporter]).
		if h, ok := srv.(specserver.CommandImplementationReporter); ok {
			for _, id := range accepted {
				if !h.Handles(id) {
					tb.Errorf("%s: accepted command 0x%02X has no handler", def.Name, id)
				}
			}
		}
		slices.Sort(want)
		got := slices.Sorted(slices.Values(generated))
		if !slices.Equal(got, want) {
			tb.Errorf("%s: GeneratedCommandList %v, want %v", def.Name, got, want)
		}
		for _, id := range accepted {
			if c := def.Command(id, spec.Request); c != nil {
				if got := max(datatype.PrivilegeOperate, desc.InvokePrivilege[id]); got != c.Access.WritePrivilege() {
					tb.Errorf("%s.%s: invoke privilege %d, want %d", def.Name, c.Name, got, c.Access.WritePrivilege())
				}
			}
		}
	}

	{
		events := desc.Events
		for ei := range def.Events {
			e := &def.Events[ei]
			checkPresence(tb, def.Name, "event", e.Name, e.Conformance.Applicability(ctx), slices.Contains(events, e.ID))
		}
		for _, id := range events {
			if def.Event(id) == nil {
				tb.Errorf("%s: listed event 0x%02X is not defined by the definition", def.Name, id)
			}
		}
	}
}

// checkAttributeList holds a server's AttributeList against def's
// conformance: every mandatory attribute listed, none disallowed or
// undefined (the globals admitted with globalsListed).
func checkAttributeList(tb testing.TB, def *spec.Cluster, ctx schema.FeatureContext, attrs []datatype.AttributeID, globalsListed bool) {
	tb.Helper()
	for ai := range def.Attributes {
		a := &def.Attributes[ai]
		checkPresence(tb, def.Name, "attribute", a.Name, a.Conformance.Applicability(ctx), slices.Contains(attrs, a.ID))
	}
	for _, id := range attrs {
		if globalsListed && id >= spec.AttrGeneratedCommandList {
			continue
		}
		if def.Attribute(id) == nil {
			tb.Errorf("%s: lists undefined attribute 0x%04X", def.Name, id)
		}
	}
}

func checkPresence(tb testing.TB, cluster, kind, name string, a schema.Applicability, has bool) {
	tb.Helper()
	switch {
	case a == schema.ApplicabilityMandatory && !has:
		tb.Errorf("%s: mandatory %s %s missing", cluster, kind, name)
	case a == schema.ApplicabilityNone && has:
		tb.Errorf("%s: %s %s listed but disallowed", cluster, kind, name)
	}
}

func checkWrites(tb testing.TB, srv contract.ClusterServer, def *spec.Cluster, attrs []datatype.AttributeID, write func(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)) {
	tb.Helper()
	wp := srv.MatterDescribe().WritePrivilege
	for _, id := range attrs {
		a := def.Attribute(id)
		if a == nil {
			continue
		}
		if a.Writable() {
			if got := max(datatype.PrivilegeOperate, wp[id]); got != a.Access.WritePrivilege() {
				tb.Errorf("%s.%s: write privilege %d, want %d", def.Name, a.Name, got, a.Access.WritePrivilege())
			}
			continue
		}
		_, err := write(context.Background(), id, nil)
		var sce im.StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedWrite {
			tb.Errorf("%s.%s: write to a read-only attribute answered %v, want UNSUPPORTED_WRITE", def.Name, a.Name, err)
		}
	}
}

// CheckHandWrittenServer is [CheckServer] for a hand-written server that
// is not built on def (the cluster/core servers ADR 0013 skips): the
// FeatureMap is the server's own, held to the bits def defines and to
// def's feature conformance ([spec.CheckFeatures]), and a write reaches
// the server through the dispatcher's schema gate
// (schema.AttributeWritable, endpoint/dispatcher.go), which answers a
// read-only attribute UNSUPPORTED_WRITE before the server sees it — as
// matter.js's AttributeWriteResponse.ts:238-241 at 2fc8945be answers it.
func CheckHandWrittenServer(tb testing.TB, srv contract.ClusterServer, def *spec.Cluster) {
	tb.Helper()
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	features, ok := v.(uint32)
	if !ok {
		tb.Fatalf("%s: FeatureMap = %v, want a uint32", def.Name, v)
	}
	if extra := features &^ def.FeatureMask(); extra != 0 {
		tb.Errorf("%s: FeatureMap 0x%X sets bits 0x%X the definition does not define", def.Name, features, extra)
	}
	if err := spec.CheckFeatures(def, features); err != nil {
		tb.Errorf("%s: FeatureMap 0x%X: %v", def.Name, features, err)
	}
	checkServer(tb, srv, def, features, func(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
		if writable, known := schema.AttributeWritable(def.ID, attrID); known && !writable {
			return nil, unsupportedWrite{}
		}
		return srv.MatterWrite(ctx, attrID, value)
	}, true)
}

// unsupportedWrite is the gate's UNSUPPORTED_WRITE.
type unsupportedWrite struct{}

func (unsupportedWrite) Error() string                     { return "unsupported write" }
func (unsupportedWrite) MatterStatusCode() contract.Status { return contract.StatusUnsupportedWrite }
