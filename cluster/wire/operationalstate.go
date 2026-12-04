// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package wire

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/tlv"
)

// Manufacturer-specific operational state and error state ids carry a
// label: the OperationalStateLabel / ErrorStateLabel conformance is
// "OperationalStateID >= 128 & OperationalStateID <= 191"
// (operational-state.element.ts:93-95, :110-113).
const (
	OperationalStateManufacturerMin uint8 = 0x80
	OperationalStateManufacturerMax uint8 = 0xBF
)

// HasOperationalStateLabel reports whether a state or error id lies in the
// manufacturer-specific range, where the struct carries its label.
func HasOperationalStateLabel(id uint8) bool {
	return id >= OperationalStateManufacturerMin && id <= OperationalStateManufacturerMax
}

// OperationalStateStruct is one OperationalStateList entry
// (operational-state.element.ts:90-97): [0] OperationalStateID enum8,
// [1] OperationalStateLabel string max 64, present for a
// manufacturer-specific id only.
type OperationalStateStruct struct {
	OperationalStateID    uint8
	OperationalStateLabel string
}

// ErrorStateStruct is the OperationalError attribute, the
// CommandResponseState field and the OperationalError event's ErrorState
// (operational-state.element.ts:107-115): [0] ErrorStateID enum8,
// [1] ErrorStateLabel string max 64, present for a manufacturer-specific
// id only, [2] ErrorStateDetails string max 64, optional — present when
// not empty.
type ErrorStateStruct struct {
	ErrorStateID      uint8
	ErrorStateLabel   string
	ErrorStateDetails string
}

// OperationalCommandResponse is the response (0x04) to Pause, Stop,
// Start, Resume and GoHome: [0] CommandResponseState
// (operational-state.element.ts:74-80).
type OperationalCommandResponse struct {
	CommandResponseState ErrorStateStruct
}

// OperationalErrorEvent is the OperationalError event (0x00, critical):
// [0] ErrorState (operational-state.element.ts:45-48).
type OperationalErrorEvent struct {
	ErrorState ErrorStateStruct
}

// ElapsedS is a nullable elapsed-s (uint32 seconds) value.
type ElapsedS struct {
	Null    bool
	Seconds uint32
}

// OperationCompletionEvent is the OperationCompletion event (0x01, info,
// operational-state.element.ts:50-55): [0] CompletionErrorCode enum8,
// [1] TotalOperationalTime elapsed-s (optional, nullable), [2] PausedTime
// elapsed-s (optional, nullable). A nil pointer leaves the field out.
type OperationCompletionEvent struct {
	CompletionErrorCode  uint8
	TotalOperationalTime *ElapsedS
	PausedTime           *ElapsedS
}

// The values below encode through the generated codecs of
// cluster/spec/operationalstate (spec.Encodable), so the bridge writes
// them as matter.js's TlvOfModel does. RvcOperationalState generates the
// same five codecs (cluster/spec/rvcoperationalstate), so one conversion
// serves both derivations; TestOperationalStateCodecsAgreeWithRvc holds
// that.

// generated returns e as the generated ErrorStateStruct: the label only
// for a manufacturer-specific id (its conformance), the details only when
// set.
func (e ErrorStateStruct) generated() opdef.ErrorStateStruct {
	out := opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateEnum(e.ErrorStateID)}
	if HasOperationalStateLabel(e.ErrorStateID) {
		label := e.ErrorStateLabel
		out.ErrorStateLabel = &label
	}
	if e.ErrorStateDetails != "" {
		details := e.ErrorStateDetails
		out.ErrorStateDetails = &details
	}
	return out
}

// EncodeTLV implements spec.Encodable with the generated codec.
func (e ErrorStateStruct) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) { e.generated().EncodeTLV(enc, tag) }

// generated returns s as the generated OperationalStateStruct: the label
// only for a manufacturer-specific id (its conformance).
func (s OperationalStateStruct) generated() opdef.OperationalStateStruct {
	out := opdef.OperationalStateStruct{OperationalStateId: opdef.OperationalStateEnum(s.OperationalStateID)}
	if HasOperationalStateLabel(s.OperationalStateID) {
		label := s.OperationalStateLabel
		out.OperationalStateLabel = &label
	}
	return out
}

// EncodeTLV implements spec.Encodable with the generated codec.
func (s OperationalStateStruct) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	s.generated().EncodeTLV(enc, tag)
}

// OperationalStateList is the OperationalStateList attribute value: a list
// of OperationalStateStruct, encoded by the generated codec, so the bridge
// encodes a []OperationalStateStruct by converting it.
type OperationalStateList []OperationalStateStruct

// EncodeTLV implements spec.Encodable.
func (l OperationalStateList) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	out := make(spec.List[opdef.OperationalStateStruct], len(l))
	for i, s := range l {
		out[i] = s.generated()
	}
	out.EncodeTLV(enc, tag)
}

// EncodeTLV implements spec.Encodable with the generated codec.
func (r OperationalCommandResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	opdef.OperationalCommandResponse{CommandResponseState: r.CommandResponseState.generated()}.EncodeTLV(enc, tag)
}

// EncodeTLV implements spec.Encodable with the generated codec.
func (e OperationalErrorEvent) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	opdef.OperationalErrorEvent{ErrorState: e.ErrorState.generated()}.EncodeTLV(enc, tag)
}

// nullable returns v as the generated optional, nullable elapsed-s: nil
// stays nil (the field is left out).
func (v *ElapsedS) nullable() *spec.Nullable[uint32] {
	if v == nil {
		return nil
	}
	return &spec.Nullable[uint32]{Value: v.Seconds, Null: v.Null}
}

// EncodeTLV implements spec.Encodable with the generated codec.
func (e OperationCompletionEvent) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	opdef.OperationCompletionEvent{
		CompletionErrorCode:  e.CompletionErrorCode,
		TotalOperationalTime: e.TotalOperationalTime.nullable(),
		PausedTime:           e.PausedTime.nullable(),
	}.EncodeTLV(enc, tag)
}
