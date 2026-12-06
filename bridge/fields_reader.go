// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// commandFieldsReader is the [im.CommandFieldsReader] the bridge plugs
// into [im.UnmarshalInvokeRequestTLV]. A request of a cluster with a
// registered generated definition decodes through it
// ([decodeByDefinition]) into the generated request struct
// (<cluster>def.<Command>Request) every server takes as its one form —
// one decoder, from one source (ADR 0026 principle 3), the cluster/core
// servers of the commissioning, security, group and scene clusters
// included (O6). The one hand-read request ([handReader], AddScene) is
// first held to its definition's request check ([heldByDefinition]), as
// every other request is. A command no definition decodes is salvaged as a
// tag map.
//
// Decode failures wrap with the cluster / command identifier so operator
// triage stays specific.
func commandFieldsReader(path im.ConcreteCommandPath, dec *tlv.Decoder, el tlv.Element) (any, error) {
	if def, read := handReader(path); read != nil {
		return heldByDefinition(def, path, dec, el, read)
	}
	// Every other cluster with a generated definition (cluster/spec/...)
	// decodes its request payloads through it, with the statuses
	// matter.js's request schema answers a rejected payload with.
	if fields, ok, err := decodeByDefinition(path, dec, el); ok {
		return fields, err
	}
	// Unknown command-path: salvage as a tag-keyed map[uint8]any so the
	// cluster server gets the field payload regardless of whether the
	// bridge has a typed decoder yet. Without this every Apple-driven
	// invoke on a non-commissioning cluster reaches MatterInvoke with
	// fields=nil — silently breaking dimming (LevelControl.MoveToLevel),
	// blinds (WindowCovering.GoToLiftPercentage), color (ColorControl.*),
	// thermostat setpoint, and lock-with-PIN commands.
	return decodeGenericTagMap(dec)
}

// handRead is a hand-written request reader: ok is false for a command it
// does not decode.
type handRead func(path im.ConcreteCommandPath, dec *tlv.Decoder) (fields any, ok bool, err error)

// handReader is the hand-written reader of path's command and the
// definition its request is held to; nil for every command but one.
// ScenesManagement's AddScene keeps its hand reader: the generated
// AttributeValuePairStruct keeps one of two equal value tags, where the
// server refuses a pair that carries the same value twice
// (notes/review/read-core-readers-inventory.md, the one request that does
// not map onto its definition without a change). Every other request of
// the cluster/core servers decodes through its definition.
func handReader(path im.ConcreteCommandPath) (*spec.Cluster, handRead) {
	if path.Cluster == scenesdef.ClusterID && path.Command == scenesdef.CmdAddScene {
		return scenesdef.Definition, scenesFieldsReader
	}
	return nil, nil
}

// heldByDefinition reads a request the bridge decodes by hand into a node,
// holds it to its definition's request check — the request schema matter.js
// validates every request against before the server runs, with the
// server's relaxations the definition carries
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:474-487 at
// db91886c; [spec.Command.DecodeRequest]) — and hands the same fields to
// the hand-written reader. A command with fields the reader decodes is
// handed on as a [specserver.HandForm]: the generated form the definition
// decoded, which the endpoint dispatcher's model gate judges, beside the
// reader's, which the server takes. A command the reader does not decode goes on to
// the definition's decoder, else is salvaged as a tag map, as before. The
// fields container is consumed, so every refusal says so
// ([im.FieldsContainerConsumed]).
func heldByDefinition(def *spec.Cluster, path im.ConcreteCommandPath, dec *tlv.Decoder, el tlv.Element, read handRead) (any, error) {
	n, err := spec.ReadContainer(dec, el)
	if err != nil {
		return nil, fieldsReadError(fmt.Sprintf("%s command 0x%02X", def.Name, path.Command), err)
	}
	cmd := def.Command(path.Command, spec.Request)
	if cmd != nil && cmd.Decode == nil {
		// A command the definition knows but cannot check: the hand
		// reader's own checks are gone (R2-P6-test-0811), so it is not
		// read unchecked — refused, fail-closed. No command of the
		// hand-read clusters is such today (40 of 40 have a decoder).
		return nil, &spec.FieldError{Status: im.StatusInvalidCommand, Msg: fmt.Sprintf("%s.%s: no request decoder to hold the request to", def.Name, cmd.Name)}
	}
	if cmd != nil {
		generated, err := cmd.DecodeRequest(n)
		if err != nil {
			return nil, err
		}
		// The hand reader reads the checked request: the top-level fields
		// the definition defines, each the element the check judged. A
		// member the definition does not know — skipped whole by its
		// decoder, as matter.js skips an unknown field
		// (packages/types/src/tlv/TlvObject.ts:215-217 at db91886c) — never
		// reaches a reader that would descend into it and read its inner
		// tags as the command's own (R2-P6-wire-0440).
		n = definedFields(n, cmd)
		// Only a request its definition checked reaches a hand reader: a
		// command the definition does not know goes on to the salvage
		// below, and the dispatcher answers its path.
		sub, _, err := reopen(n)
		if err != nil {
			return nil, err
		}
		fields, ok, err := read(path, sub)
		if ok {
			if err != nil || len(cmd.Fields) == 0 || reflect.TypeOf(fields) == reflect.TypeOf(generated) {
				return fields, consumed(err)
			}
			// The model gate judges the generated form the definition
			// decoded from these bytes; the server takes its own
			// (specserver.HandForm, decision 339 — no mapping between the two
			// Go types is consulted).
			return specserver.HandForm{Generated: generated, Hand: fields}, nil
		}
		if err != nil {
			return nil, consumed(err)
		}
	}
	sub, open, err := reopen(n)
	if err != nil {
		return nil, err
	}
	if fields, ok, err := decodeByDefinition(path, sub, open); ok {
		return fields, consumed(err)
	}
	if sub, _, err = reopen(n); err != nil {
		return nil, err
	}
	fields, err := decodeGenericTagMap(sub)
	return fields, consumed(err)
}

// definedFields returns the request tree n with only the top-level members
// whose context tag is one of cmd's fields; anonymous and profile-tagged
// members, and context tags the command does not define, are left out.
func definedFields(n spec.Node, cmd *spec.Command) spec.Node {
	out := spec.Node{El: n.El, Children: make([]spec.Node, 0, len(n.Children))}
	for _, c := range n.Children {
		if c.El.Tag.Kind != tlv.TagKindContext {
			continue
		}
		if slices.ContainsFunc(cmd.Fields, func(f spec.Field) bool { return f.ID == c.El.Tag.Number }) {
			out.Children = append(out.Children, c)
		}
	}
	return out
}

// fieldsReadError is the refusal of command fields [spec.ReadContainer]
// could not read as a tree. An array with a tagged element is a payload
// the command's schema does not decode — INVALID_COMMAND for this command
// alone, as matter.js answers a payload its schema refuses
// (packages/types/src/tlv/TlvArray.ts:77-78 throws,
// packages/protocol/src/action/server/CommandInvokeResponse.ts:549-563 at
// db021da0 turns it into InvalidCommandError); the container has been read
// through, which the [spec.FieldError] says. Any other failure is a
// malformed request and passes without a status.
func fieldsReadError(what string, err error) error {
	if errors.Is(err, spec.ErrArrayElementTag) {
		return &spec.FieldError{Status: im.StatusInvalidCommand, Msg: fmt.Sprintf("%s: %v", what, err)}
	}
	return fmt.Errorf("%s: %w", what, err)
}

// reopen is a decoder over n's encoding, positioned inside its container
// as a [im.CommandFieldsReader] receives it, and the container's opening
// element.
func reopen(n spec.Node) (*tlv.Decoder, tlv.Element, error) {
	enc := tlv.NewEncoder()
	n.EncodeTLV(enc, n.El.Tag)
	raw, err := enc.Bytes()
	if err != nil {
		return nil, tlv.Element{}, fmt.Errorf("fields: %w", err)
	}
	d := tlv.NewDecoder(raw)
	open, err := d.Next()
	if err != nil {
		return nil, tlv.Element{}, fmt.Errorf("fields: %w", err)
	}
	return d, open, nil
}

// consumedReject is a reader's typed reject after [heldByDefinition] read
// the fields container through its end.
type consumedReject struct{ error }

// MatterStatusCode implements [im.StatusCodeError].
func (e consumedReject) MatterStatusCode() im.StatusCode {
	if sce, ok := errors.AsType[im.StatusCodeError](e.error); ok {
		return sce.MatterStatusCode()
	}
	return im.StatusSuccess
}

// FieldsContainerConsumed implements [im.FieldsContainerConsumed].
func (consumedReject) FieldsContainerConsumed() bool { return true }

// Unwrap returns the reader's error.
func (e consumedReject) Unwrap() error { return e.error }

// consumed marks a typed reject as one that consumed the container; nil
// and an error without a status (a malformed request) pass as they are.
func consumed(err error) error {
	if _, ok := errors.AsType[im.StatusCodeError](err); !ok {
		return err
	}
	return consumedReject{err}
}

// decodeGenericTagMap drains the current container into a
// map[uint8]any keyed by context-tag number, preserving the field
// payload for cluster servers that don't yet have a typed decoder.
// Skips nested containers (drains them) — typed decoders cover the
// nested-struct cases. Returns nil-map when the container is empty.
func decodeGenericTagMap(dec *tlv.Decoder) (map[uint8]any, error) {
	var out map[uint8]any
	for {
		el, err := dec.Next()
		if err != nil {
			return nil, fmt.Errorf("generic fields: %w", err)
		}
		if el.IsEndContainer {
			return out, nil
		}
		if el.IsContainer {
			if err := drainContainer(dec); err != nil {
				return nil, fmt.Errorf("drain nested container: %w", err)
			}
			continue
		}
		if el.Tag.Kind != tlv.TagKindContext {
			continue
		}
		if out == nil {
			out = make(map[uint8]any, 4)
		}
		tag := uint8(el.Tag.Number & 0xFF)
		switch {
		case el.Type >= tlv.TypeUnsignedInt1 && el.Type <= tlv.TypeUnsignedInt8:
			out[tag] = el.Uint
		case el.Type >= tlv.TypeSignedInt1 && el.Type <= tlv.TypeSignedInt8:
			out[tag] = el.Int
		case el.Type == tlv.TypeBoolFalse || el.Type == tlv.TypeBoolTrue:
			out[tag] = el.Bool
		case el.Type == tlv.TypeFloat4 || el.Type == tlv.TypeFloat8:
			out[tag] = el.Float
		case el.Type >= tlv.TypeUTF8Str1 && el.Type <= tlv.TypeUTF8Str8:
			out[tag] = el.String
		case el.IsNull:
			out[tag] = nil
		}
		if el.Type >= tlv.TypeOctetStr1 && el.Type <= tlv.TypeOctetStr8 {
			out[tag] = append([]byte(nil), el.Octets...)
		}
	}
}

// rewriteInvokeResponseCommand updates ent.Path.Command from the
// request command ID to the response command ID per Matter §10.6.7
// — chip-tool's TypedCommandCallback decodes the response payload by
// looking up the path's command ID in its response-type table, so
// echoing the request command ID makes it surface
// `CHIP_ERROR_SCHEMA_MISMATCH` even on a structurally valid payload.
//
// Only applied when ent has a Response (status-only entries already
// carry the request command ID by spec).
func rewriteInvokeResponseCommand(ent *im.InvokeResponseEntry) {
	if ent.IsStatus || ent.Response == nil {
		return
	}
	if x, ok := ent.Response.(spec.ResponsePayload); ok {
		// A response payload — generated, or a cluster/core server's
		// (#121) — names its own response command.
		_, ent.Path.Command = x.ResponseCommand()
	}
	// Unknown response types (status-only commands wrapped) leave
	// the path alone — the writer emits an empty struct + the
	// request command ID, which chip-tool tolerates for void
	// responses.
}

// drainContainer consumes elements until the matching EndContainer.
// Caller has already entered the container via dec.Next() returning
// a TLV container element.
func drainContainer(dec *tlv.Decoder) error {
	depth := 1
	for depth > 0 {
		el, err := dec.Next()
		if err != nil {
			return err
		}
		if el.IsContainer {
			depth++
		}
		if el.IsEndContainer {
			depth--
		}
	}
	return nil
}
