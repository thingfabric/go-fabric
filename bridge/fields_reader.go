// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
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
// included (O6; ScenesManagement's AddScene too since the review of PR A,
// R4). A command no definition decodes is salvaged as a tag map.
//
// Decode failures wrap with the cluster / command identifier so operator
// triage stays specific.
func commandFieldsReader(path im.CommandPath, dec *tlv.Decoder, el tlv.Element) (any, error) {
	// Every cluster with a generated definition (cluster/spec/...)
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

// fieldsReadError is the refusal of command fields [spec.ReadContainer]
// could not read as a tree. An array with a tagged element is a payload
// the command's schema does not decode — INVALID_COMMAND for this command
// alone, as matter.js answers a payload its schema refuses
// (packages/types/src/tlv/TlvArray.ts:77-78 throws,
// packages/protocol/src/action/server/CommandInvokeResponse.ts:549-563 at
// effbe2151 turns it into InvalidCommandError); the container has been read
// through, which the [spec.FieldError] says. Any other failure is a
// malformed request and passes without a status.
func fieldsReadError(what string, err error) error {
	if errors.Is(err, spec.ErrArrayElementTag) {
		return &spec.FieldError{Status: contract.StatusInvalidCommand, Msg: fmt.Sprintf("%s: %v", what, err)}
	}
	return fmt.Errorf("%s: %w", what, err)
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
// request command ID to the response command ID per Matter §10.6.13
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
