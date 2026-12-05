// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package wire

import (
	"errors"

	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// ClosureControlClusterID is the Matter cluster identifier for
// ClosureControl.
//
// Mirrors matter.js packages/model/src/standard/elements/closure-control.element.ts:20.
const ClosureControlClusterID datatype.ClusterID = 0x0104

// ClosureControl attribute IDs.
//
// Mirrors matter.js closure-control.element.ts:37-56.
const (
	ClosureControlAttrCountdownTime       datatype.AttributeID = 0x0000
	ClosureControlAttrMainState           datatype.AttributeID = 0x0001
	ClosureControlAttrCurrentErrorList    datatype.AttributeID = 0x0002
	ClosureControlAttrOverallCurrentState datatype.AttributeID = 0x0003
	ClosureControlAttrOverallTargetState  datatype.AttributeID = 0x0004
	ClosureControlAttrLatchControlModes   datatype.AttributeID = 0x0005
)

// ClosureControl command IDs.
//
// Mirrors matter.js closure-control.element.ts:75-85.
const (
	ClosureControlCmdStop      datatype.CommandID = 0x00
	ClosureControlCmdMoveTo    datatype.CommandID = 0x01
	ClosureControlCmdCalibrate datatype.CommandID = 0x02
)

// ClosureControl event IDs.
//
// Mirrors matter.js closure-control.element.ts:58-73.
const (
	ClosureControlEventOperationalError   datatype.EventID = 0x00
	ClosureControlEventMovementCompleted  datatype.EventID = 0x01
	ClosureControlEventEngageStateChanged datatype.EventID = 0x02
	ClosureControlEventSecureStateChanged datatype.EventID = 0x03
)

// ClosureControl FeatureMap bits.
//
// Mirrors matter.js closure-control.element.ts:25-33. The conformance
// column matters as much as the bit position: VT and PD and CL are all
// "[PS]", so advertising any of them without Positioning produces a
// FeatureMap the spec does not allow.
const (
	ClosureControlFeaturePositioning      uint32 = 1 << 0 // PS
	ClosureControlFeatureMotionLatching   uint32 = 1 << 1 // LT
	ClosureControlFeatureInstantaneous    uint32 = 1 << 2 // IS
	ClosureControlFeatureSpeed            uint32 = 1 << 3 // SP, [PS & !IS]
	ClosureControlFeatureVentilation      uint32 = 1 << 4 // VT, [PS]
	ClosureControlFeaturePedestrian       uint32 = 1 << 5 // PD, [PS]
	ClosureControlFeatureCalibration      uint32 = 1 << 6 // CL, [PS]
	ClosureControlFeatureProtection       uint32 = 1 << 7 // PT
	ClosureControlFeatureManuallyOperable uint32 = 1 << 8 // MO
)

// ClosureCurrentPosition is the CurrentPositionEnum reported inside
// OverallCurrentState.
//
// Mirrors matter.js closure-control.element.ts:88-95. OpenedForPedestrian
// is conformance PD and OpenedForVentilation is conformance VT, so a
// server reports them only when it advertises that feature.
type ClosureCurrentPosition uint8

// ClosureCurrentPosition values.
const (
	ClosureCurrentPositionFullyClosed          ClosureCurrentPosition = 0
	ClosureCurrentPositionFullyOpened          ClosureCurrentPosition = 1
	ClosureCurrentPositionPartiallyOpened      ClosureCurrentPosition = 2
	ClosureCurrentPositionOpenedForPedestrian  ClosureCurrentPosition = 3
	ClosureCurrentPositionOpenedForVentilation ClosureCurrentPosition = 4
	ClosureCurrentPositionOpenedAtSignature    ClosureCurrentPosition = 5
)

// ClosureTargetPosition is the TargetPositionEnum accepted by MoveTo and
// reported inside OverallTargetState.
//
// Mirrors matter.js closure-control.element.ts:97-104.
type ClosureTargetPosition uint8

// ClosureTargetPosition values.
const (
	ClosureTargetPositionMoveToFullyClosed         ClosureTargetPosition = 0
	ClosureTargetPositionMoveToFullyOpen           ClosureTargetPosition = 1
	ClosureTargetPositionMoveToPedestrianPosition  ClosureTargetPosition = 2
	ClosureTargetPositionMoveToVentilationPosition ClosureTargetPosition = 3
	ClosureTargetPositionMoveToSignaturePosition   ClosureTargetPosition = 4
)

// ClosureMainState is the MainStateEnum reported on attribute 0x0001.
//
// Mirrors matter.js closure-control.element.ts:106-116.
type ClosureMainState uint8

// ClosureMainState values.
const (
	ClosureMainStateStopped          ClosureMainState = 0
	ClosureMainStateMoving           ClosureMainState = 1
	ClosureMainStateWaitingForMotion ClosureMainState = 2
	ClosureMainStateError            ClosureMainState = 3
	ClosureMainStateCalibrating      ClosureMainState = 4
	ClosureMainStateProtected        ClosureMainState = 5
	ClosureMainStateDisengaged       ClosureMainState = 6
	ClosureMainStateSetupRequired    ClosureMainState = 7
)

// ClosureError is the ClosureErrorEnum carried in CurrentErrorList and
// in the OperationalError event.
//
// Mirrors matter.js closure-control.element.ts:118-125.
type ClosureError uint8

// ClosureError values.
const (
	ClosureErrorPhysicallyBlocked    ClosureError = 0
	ClosureErrorBlockedBySensor      ClosureError = 1
	ClosureErrorTemperatureLimited   ClosureError = 2
	ClosureErrorMaintenanceRequired  ClosureError = 3
	ClosureErrorInternalInterference ClosureError = 4
)

// ClosureErrorList is CurrentErrorList (attribute 0x0002): a TLV array of
// ClosureErrorEnum, constraint "max 10[all]".
//
// It is a named type rather than a bare []uint8 on purpose. []uint8 is
// []byte in Go, so the attribute writer's `case []byte` would claim it
// and encode an octet string where the controller expects an array — a
// wire-shape error that decodes without complaint on some stacks and
// aborts the read on others.
type ClosureErrorList []ClosureError

// ClosureErrorListMax is the "max 10[all]" constraint on CurrentErrorList.
//
// Mirrors matter.js closure-control.element.ts:41.
const ClosureErrorListMax = 10

// ClosureOverallCurrentState is OverallCurrentStateStruct (attribute
// 0x0003).
//
// Mirrors matter.js closure-control.element.ts:127-138. Every field is
// conformance-gated: Position is PS, Latch is LT, Speed is SP, and only
// SecureState is mandatory. Fields whose feature the server does not
// advertise are absent from the wire entirely, not encoded as null — a
// null says "this exists and has no value", which is a different claim.
//
// Position and SecureState both carry quality X, so a nil pointer is the
// value "null" and an absent feature is a nil field the encoder skips.
type ClosureOverallCurrentState struct {
	// Position is field 0, conformance PS, quality X.
	Position *ClosureCurrentPosition
	// SecureState is field 3, conformance M, quality X.
	SecureState *bool
	// Latch is field 1, conformance LT, quality X: written — null for a
	// nil pointer — only when HasLatch, the server advertising
	// MotionLatching.
	Latch    *bool
	HasLatch bool
	// Speed is field 2, conformance SP: written when non-nil, which a
	// server advertising Speed always sets.
	Speed *ccdef.ThreeLevelAutoEnum
}

// ClosureOverallTargetState is OverallTargetStateStruct (attribute
// 0x0004).
//
// Mirrors matter.js closure-control.element.ts:140-145.
type ClosureOverallTargetState struct {
	// Position is field 0, conformance PS, quality X.
	Position *ClosureTargetPosition
	// Latch is field 1, conformance LT, quality X: written — null for a
	// nil pointer — only when HasLatch.
	Latch    *bool
	HasLatch bool
	// Speed is field 2, conformance SP: written when non-nil.
	Speed *ccdef.ThreeLevelAutoEnum
}

// EncodeTLV implements spec.Encodable with the generated codec of
// CurrentErrorList, list[ClosureErrorEnum].
func (l ClosureErrorList) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	out := make([]ccdef.ClosureErrorEnum, len(l))
	for i, e := range l {
		out[i] = ccdef.ClosureErrorEnum(e)
	}
	spec.PutList(spec.PutUint[ccdef.ClosureErrorEnum])(enc, tag, out)
}

// EncodeTLV implements spec.Encodable with the generated
// OverallCurrentStateStruct codec. Position is always written (null for a
// nil pointer): the server always serves Positioning. Latch is written
// with HasLatch, Speed when set. A nil *ClosureOverallCurrentState is the
// attribute's null.
func (s *ClosureOverallCurrentState) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	if s == nil {
		enc.PutNull(tag)
		return
	}
	out := ccdef.OverallCurrentStateStruct{Position: &spec.Nullable[ccdef.CurrentPositionEnum]{Null: true}, SecureState: spec.Nullable[bool]{Null: true}}
	if s.Position != nil {
		out.Position.Null, out.Position.Value = false, ccdef.CurrentPositionEnum(*s.Position)
	}
	if s.SecureState != nil {
		out.SecureState = spec.Nullable[bool]{Value: *s.SecureState}
	}
	out.Latch, out.Speed = nullableLatch(s.HasLatch, s.Latch), s.Speed
	out.EncodeTLV(enc, tag)
}

// EncodeTLV implements spec.Encodable with the generated
// OverallTargetStateStruct codec. Position is always written (null for a
// nil pointer); Latch is written with HasLatch, Speed when set. A nil
// *ClosureOverallTargetState is the attribute's null.
func (s *ClosureOverallTargetState) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	if s == nil {
		enc.PutNull(tag)
		return
	}
	out := ccdef.OverallTargetStateStruct{Position: &spec.Nullable[ccdef.TargetPositionEnum]{Null: true}}
	if s.Position != nil {
		out.Position.Null, out.Position.Value = false, ccdef.TargetPositionEnum(*s.Position)
	}
	out.Latch, out.Speed = nullableLatch(s.HasLatch, s.Latch), s.Speed
	out.EncodeTLV(enc, tag)
}

// nullableLatch is the Latch field of a state struct: absent without
// MotionLatching, null for an unknown latch, the value otherwise.
func nullableLatch(has bool, latch *bool) *spec.Nullable[bool] {
	switch {
	case !has:
		return nil
	case latch == nil:
		return &spec.Nullable[bool]{Null: true}
	}
	return &spec.Nullable[bool]{Value: *latch}
}

// OverallCurrentState / OverallTargetState field tags.
//
// Mirrors matter.js closure-control.element.ts:128-144.
const (
	ClosureOverallStateFieldPosition    uint8 = 0
	ClosureOverallStateFieldLatch       uint8 = 1
	ClosureOverallStateFieldSpeed       uint8 = 2
	ClosureOverallStateFieldSecureState uint8 = 3
)

// ErrClosureControlMalformed is returned for malformed ClosureControl
// command payloads.
var ErrClosureControlMalformed = errors.New("wire: ClosureControl command malformed")
