// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"errors"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/internal/valueenc"
	"thingfabric.dev/go-fabric/tlv"
)

// The command and composition signals the bridge hands the node's
// recorders through the pairing sink (internal/pairsignal;
// notes/reads/2026-12-14-fact-composition-command-report.md §A.4, §B):
// every answered element of an Invoke or a Write with the status, the
// layer that created it (the request's [pairsignal.Trace]), the handler's
// run and the payload's summary — never a value the model marks secret —
// a Write or an Invoke refused as a whole, and the endpoints a request
// names. Each is a no-op without a recorder.

// commandTrace is ctx carrying a trace the interaction model and the
// dispatcher mark the origin of each status into, nil without a
// recorder.
func (b *Bridge) commandTrace(ctx context.Context) (context.Context, *pairsignal.Trace) {
	if !b.pairSignalsOn() {
		return ctx, nil
	}
	return pairsignal.WithTrace(ctx, b.clk().Now)
}

// elementKey names one element of a request: a command or an attribute
// at an endpoint.
type elementKey struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	element  uint32
}

// toggleExpect marks a command whose implied value is the opposite of the
// value before.
const toggleExpect = "!"

// commandTarget is the attribute a command implies and the value it
// implies there ([toggleExpect] for the opposite of the value before),
// false for a command whose effect the module does not name. The table is
// the module's own per-command knowledge (fact note §E.4: where the
// target is unknown, no verdict is drawn); the reference servers set the
// state in the command itself (matter.js
// packages/node/src/behaviors/on-off/OnOffServer.ts:97-101 at db91886c).
//
//nolint:unparam // OnOff's OnOff and LevelControl's CurrentLevel are both attribute 0; the table names it per cluster
func commandTarget(cluster datatype.ClusterID, command datatype.CommandID, fields any) (datatype.AttributeID, string, bool) {
	switch cluster {
	case onoffdef.ClusterID:
		switch command {
		case onoffdef.CmdOff:
			return onoffdef.AttrOnOff, "false", true
		case onoffdef.CmdOn:
			return onoffdef.AttrOnOff, "true", true
		case onoffdef.CmdToggle:
			return onoffdef.AttrOnOff, toggleExpect, true
		}
	case levelcontroldef.ClusterID:
		switch f := fields.(type) {
		case levelcontroldef.MoveToLevelRequest:
			return levelcontroldef.AttrCurrentLevel, canonOr(f.Level), true
		case *levelcontroldef.MoveToLevelRequest:
			if f != nil {
				return levelcontroldef.AttrCurrentLevel, canonOr(f.Level), true
			}
		case levelcontroldef.MoveToLevelWithOnOffRequest:
			return levelcontroldef.AttrCurrentLevel, canonOr(f.Level), true
		case *levelcontroldef.MoveToLevelWithOnOffRequest:
			if f != nil {
				return levelcontroldef.AttrCurrentLevel, canonOr(f.Level), true
			}
		}
	}
	return 0, "", false
}

// canonOr is [pairsignal.Canon] of v, "" when it renders none.
func canonOr(v any) string {
	s, _ := pairsignal.Canon(v)
	return s
}

// readCanon is the attribute's value as [pairsignal.Canon] renders it,
// read without an access check (as [readCluster]); false when it does
// not read or is no scalar.
func readCanon(ctx context.Context, d im.Dispatcher, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attr datatype.AttributeID) (string, bool) {
	path := im.ConcreteAttributePath{Endpoint: endpoint, Cluster: cluster, Attribute: attr, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	return canonRead(d.Read(ctx, contract.InternalSubject(), path))
}

// canonRead is [pairsignal.Canon] of the one value a concrete read
// returned: "null" for a null, false for another status or no result.
func canonRead(res []im.ReadResult) (string, bool) {
	if len(res) == 0 || res[0].Status != contract.StatusSuccess {
		return "", false
	}
	if res[0].Value.IsNull {
		return "null", true
	}
	return pairsignal.Canon(res[0].Value.Value)
}

// secretAttribute reports an attribute the model marks secret, or one
// holding a secret member: no value of it is compared.
func secretAttribute(cluster datatype.ClusterID, attr datatype.AttributeID) bool {
	return secretBearingAttribute(cluster, attr) != nil
}

// invokeTargets reads, before req runs, the attribute each concrete
// command of it implies; nil without a recorder.
func (b *Bridge) invokeTargets(ctx context.Context, d im.Dispatcher, req im.InvokeRequest) map[elementKey]*pairsignal.Target {
	if !b.pairSignalsOn() || d == nil {
		return nil
	}
	out := map[elementKey]*pairsignal.Target{}
	for i := range req.Invokes {
		inv := &req.Invokes[i]
		at, ok := inv.Path.(im.ConcreteCommandPath)
		if !ok {
			continue
		}
		attr, expect, ok := commandTarget(at.Cluster, at.Command, inv.Fields)
		if !ok {
			continue
		}
		before, ok := readCanon(ctx, d, at.Endpoint, at.Cluster, attr)
		if !ok {
			continue
		}
		if expect == toggleExpect {
			expect = map[string]string{"true": "false", "false": "true"}[before]
		}
		out[elementKey{at.Endpoint, at.Cluster, uint32(at.Command)}] = &pairsignal.Target{
			Cluster: uint32(at.Cluster), Attribute: uint32(attr), Before: before, Expect: expect,
		}
	}
	return out
}

// writeTargets reads, before req runs, each concretely written scalar
// attribute that holds no secret; nil without a recorder.
func (b *Bridge) writeTargets(ctx context.Context, d im.Dispatcher, req im.WriteRequest) map[elementKey]*pairsignal.Target {
	if !b.pairSignalsOn() || d == nil {
		return nil
	}
	out := map[elementKey]*pairsignal.Target{}
	for i := range req.Writes {
		w := &req.Writes[i]
		p := w.Path
		if !p.HasEndpoint || !p.HasCluster || !p.HasAttribute || p.HasListIndex || secretAttribute(p.Cluster, p.Attribute) {
			continue
		}
		expect := "null"
		if !w.Value.IsNull {
			var ok bool
			if expect, ok = pairsignal.Canon(w.Value.Value); !ok {
				continue
			}
		}
		before, ok := readCanon(ctx, d, p.Endpoint, p.Cluster, p.Attribute)
		if !ok {
			continue
		}
		out[elementKey{p.Endpoint, p.Cluster, uint32(p.Attribute)}] = &pairsignal.Target{
			Cluster: uint32(p.Cluster), Attribute: uint32(p.Attribute), Before: before, Expect: expect,
		}
	}
	return out
}

// errNotEncodable is a payload the module cannot encode for its summary.
var errNotEncodable = errors.New("bridge: payload not encodable")

// payloadSummary is the summary of an encoded payload by its model: the
// top-level field names, its size, and — redacted by the model (matter.js
// isSecret, at any depth: spec.Redact, mirroring
// packages/model/src/logic/SecretRedaction.ts:13-37, :62-73 at db91886c) — its
// encoded form and its untyped JSON. Without a model only the size is
// kept: what a value holds cannot be told without one.
func payloadSummary(model *spec.Field, encoded []byte, err error) *pairsignal.Payload {
	if err != nil {
		return nil
	}
	p := &pairsignal.Payload{Size: len(encoded)}
	if model == nil {
		return p
	}
	n, err := spec.ReadElement(tlv.NewDecoder(encoded))
	if err != nil {
		return p
	}
	red := spec.Redact(model, n)
	if model.Type.Kind == spec.KindStruct {
		for _, c := range red.Children {
			p.Fields = append(p.Fields, fieldName(model, c.El.Tag))
		}
	} else {
		p.Fields = []string{model.Name}
	}
	if raw, err := valueenc.Encode(func(enc *tlv.Encoder, tag tlv.Tag) error {
		red.EncodeTLV(enc, tag)
		return nil
	}); err == nil {
		p.Redacted = raw
	}
	if j, err := spec.DecodeJSON(nil, red); err == nil {
		p.Value = string(j)
	}
	return p
}

// fieldName is the name of the struct member at tag, its number when the
// model does not define it.
func fieldName(model *spec.Field, tag tlv.Tag) string {
	if s := model.Type.Struct; s != nil && tag.Kind == tlv.TagKindContext {
		for i := range s.Fields {
			if s.Fields[i].ID == tag.Number {
				return s.Fields[i].Name
			}
		}
	}
	return "#" + strconv.FormatUint(uint64(tag.Number), 10)
}

// encodeFields is a command payload's wire form ([spec.Encodable]).
func encodeFields(v any) ([]byte, error) {
	if v == nil {
		return nil, errNotEncodable
	}
	return valueenc.Encode(func(enc *tlv.Encoder, tag tlv.Tag) error {
		if !wire.EncodeApplicationResponse(enc, tag, v) {
			return errNotEncodable
		}
		return nil
	})
}

// commandModels are the request and response models of a command, nil
// when no registered definition describes it.
func commandModels(cluster datatype.ClusterID, command datatype.CommandID) (req, resp *spec.Field) {
	def := spec.Lookup(cluster)
	if def == nil {
		return nil, nil
	}
	c := def.Command(command, spec.Request)
	if c == nil {
		return nil, nil
	}
	req = spec.CommandField(c)
	if r := def.ResponseOf(c); r != nil {
		resp = spec.CommandField(r)
	}
	return req, resp
}

// attributeModel is an attribute's model, nil when no registered
// definition describes it.
func attributeModel(cluster datatype.ClusterID, attr datatype.AttributeID) *spec.Field {
	def := spec.Lookup(cluster)
	if def == nil {
		return nil
	}
	a := def.Attribute(attr)
	if a == nil {
		return nil
	}
	return spec.AttributeField(a)
}

// interactionEvent is the [pairsignal.Interaction] of one answered
// element, its origin and handler time from the trace.
func interactionEvent(op string, subject contract.Subject, sessionID datatype.SessionID, k elementKey, status im.StatusIB, trace *pairsignal.Trace, target *pairsignal.Target) pairsignal.Event {
	e := pairsignal.Event{
		Kind: pairsignal.Interaction, Op: op, Endpoint: uint16(k.endpoint), Cluster: uint32(k.cluster), Element: k.element,
		Status: uint8(status.Status), FabricIndex: uint8(subject.Fabric), PeerNodeID: uint64(subject.NodeID),
		SessionID: uint16(sessionID), PASE: subject.IsPASE(), Timed: subject.Timed, Target: target,
	}
	if status.HasClusterStatus {
		c := status.ClusterStatus
		e.ClusterCode = &c
	}
	if m, ok := trace.Of(uint16(k.endpoint), uint32(k.cluster), k.element); ok {
		e.Duration, e.HostError, e.DebugText = m.Handler, m.HostError, m.Text
		if !status.Status.IsSuccess() || status.HasClusterStatus {
			e.Origin = m.Origin
		}
	}
	return e
}

// signalInvoke hands the recorder every answered command of req: its
// status with the origin, the handler's run, the request's and the
// response's summaries and the attribute it implies.
func (b *Bridge) signalInvoke(trace *pairsignal.Trace, subject contract.Subject, sessionID datatype.SessionID, req im.InvokeRequest, resp im.InvokeResponse, targets map[elementKey]*pairsignal.Target) {
	if trace == nil || !b.pairSignalsOn() {
		return
	}
	for i := range resp.Responses {
		ent := &resp.Responses[i]
		k := elementKey{ent.Path.Endpoint, ent.Path.Cluster, uint32(ent.Path.Command)}
		status := im.StatusIB{Status: contract.StatusSuccess}
		if ent.IsStatus {
			status = ent.Status
		}
		e := interactionEvent(pairsignal.OpInvoke, subject, sessionID, k, status, trace, targets[k])
		reqModel, respModel := commandModels(ent.Path.Cluster, ent.Path.Command)
		for j := range req.Invokes {
			inv := &req.Invokes[j]
			if inv.Path != nil && inv.Path.ClusterID() == ent.Path.Cluster && inv.Path.CommandID() == ent.Path.Command &&
				(!ent.HasCommandRef || !inv.HasCommandRef || inv.CommandRef == ent.CommandRef) {
				raw, err := encodeFields(inv.Fields)
				e.Payload = payloadSummary(reqModel, raw, err)
				break
			}
		}
		if ent.HasResponse {
			raw, err := encodeFields(ent.Response)
			e.Answer = payloadSummary(respModel, raw, err)
		}
		b.pairSignal(e)
	}
}

// signalWrite hands the recorder every answered attribute of req: its
// status with the origin, the handler's run, the written value's summary
// and the value before.
func (b *Bridge) signalWrite(trace *pairsignal.Trace, subject contract.Subject, sessionID datatype.SessionID, req im.WriteRequest, resp im.WriteResponse, targets map[elementKey]*pairsignal.Target) {
	if trace == nil || !b.pairSignalsOn() {
		return
	}
	for i := range resp.Responses {
		r := &resp.Responses[i]
		k := elementKey{r.Path.Endpoint, r.Path.Cluster, uint32(r.Path.Attribute)}
		e := interactionEvent(pairsignal.OpWrite, subject, sessionID, k, r.Status, trace, targets[k])
		for j := range req.Writes {
			w := &req.Writes[j]
			if w.Path.Cluster == r.Path.Cluster && w.Path.Attribute == r.Path.Attribute && (!w.Path.HasEndpoint || w.Path.Endpoint == r.Path.Endpoint) {
				raw, err := encodeValueIsolated(w.Value)
				e.Payload = payloadSummary(attributeModel(r.Path.Cluster, r.Path.Attribute), raw, err)
				break
			}
		}
		b.pairSignal(e)
	}
}

// signalRefused hands the recorder a Write or an Invoke refused as a
// whole with status: origin the layer, endpoints the concrete endpoints
// it named, lateBy how late a timed action came after its window.
func (b *Bridge) signalRefused(op string, sessionID datatype.SessionID, status contract.Status, origin pairsignal.Origin, endpoints []uint16, lateBy time.Duration) {
	if !b.pairSignalsOn() || len(endpoints) == 0 {
		return
	}
	subject := b.sessionSubject(sessionID, false)
	b.pairSignal(pairsignal.Event{
		Kind: pairsignal.InteractionRefused, Op: op, Status: uint8(status), Origin: origin, Endpoints: endpoints,
		FabricIndex: uint8(subject.Fabric), PeerNodeID: uint64(subject.NodeID), SessionID: uint16(sessionID), Duration: lateBy,
	})
}

// signalEndpointsNamed hands the recorder the endpoints a request named
// concretely, with the session's fabric.
func (b *Bridge) signalEndpointsNamed(op string, sessionID datatype.SessionID, endpoints []uint16) {
	if !b.pairSignalsOn() || len(endpoints) == 0 {
		return
	}
	subject := b.sessionSubject(sessionID, false)
	if subject.Fabric == 0 {
		return
	}
	b.pairSignal(pairsignal.Event{
		Kind: pairsignal.EndpointsNamed, Op: op, Endpoints: endpoints,
		FabricIndex: uint8(subject.Fabric), PeerNodeID: uint64(subject.NodeID), SessionID: uint16(sessionID),
	})
}

// addEndpoint appends ep to list once.
func addEndpoint(list []uint16, ep datatype.EndpointNumber) []uint16 {
	for _, have := range list {
		if have == uint16(ep) {
			return list
		}
	}
	return append(list, uint16(ep))
}

// invokeEndpoints are the endpoints req's commands name concretely.
func invokeEndpoints(req im.InvokeRequest) []uint16 {
	var out []uint16
	for i := range req.Invokes {
		if at, ok := req.Invokes[i].Path.(im.ConcreteCommandPath); ok {
			out = addEndpoint(out, at.Endpoint)
		}
	}
	return out
}

// writeEndpoints are the endpoints req's writes name.
func writeEndpoints(req im.WriteRequest) []uint16 {
	var out []uint16
	for i := range req.Writes {
		if p := req.Writes[i].Path; p.HasEndpoint {
			out = addEndpoint(out, p.Endpoint)
		}
	}
	return out
}

// attributeEndpoints are the endpoints attribute paths name.
func attributeEndpoints(paths []im.ConcreteAttributePath) []uint16 {
	var out []uint16
	for _, p := range paths {
		if p.HasEndpoint {
			out = addEndpoint(out, p.Endpoint)
		}
	}
	return out
}

// carriesPartsList reports a report path list holding a Descriptor
// PartsList.
func carriesPartsList(paths []im.ConcreteAttributePath) bool {
	for _, p := range paths {
		if p.Cluster == descdef.ClusterID && (!p.HasAttribute || p.Attribute == descdef.AttrPartsList) {
			return true
		}
	}
	return false
}
