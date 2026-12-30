// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec

import (
	"errors"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// RW is an element's stated read and write access, the snapshot's "rw".
// The zero value states none.
type RW uint8

// The read and write accesses.
const (
	// RWUnstated states no access.
	RWUnstated RW = iota
	// RWRead is read-only ("R").
	RWRead
	// RWWrite is write-only ("W").
	RWWrite
	// RWReadWrite reads and writes ("RW").
	RWReadWrite
	// RWReadOptionalWrite reads and may write ("R[W]").
	RWReadOptionalWrite
)

// String is the access as the snapshot states it: "R", "W", "RW", "R[W]",
// "" for none.
func (r RW) String() string {
	switch r {
	case RWRead:
		return "R"
	case RWWrite:
		return "W"
	case RWReadWrite:
		return "RW"
	case RWReadOptionalWrite:
		return "R[W]"
	default:
		return ""
	}
}

// FabricAccess is an element's fabric scoping, the snapshot's "fabric".
// The zero value is fabric-unaware.
type FabricAccess uint8

// The fabric scopings.
const (
	// FabricUnaware is an element without fabric scoping.
	FabricUnaware FabricAccess = iota
	// FabricScoped is fabric-scoped ("F").
	FabricScoped
	// FabricSensitive is fabric-sensitive ("S").
	FabricSensitive
)

// String is the scoping as the snapshot states it: "F", "S", "" for
// fabric-unaware.
func (f FabricAccess) String() string {
	switch f {
	case FabricScoped:
		return "F"
	case FabricSensitive:
		return "S"
	default:
		return ""
	}
}

// IsScoped reports whether the element is fabric-scoped or
// fabric-sensitive: either one scopes it to a fabric.
func (f FabricAccess) IsScoped() bool { return f == FabricScoped || f == FabricSensitive }

// Access is an element's effective access, the fields of matter.js's
// Access aspect. A zero privilege means the element states none; the
// readers below apply matter.js's defaults (AccessControl.ts: View to
// read, Operate to write or invoke).
type Access struct {
	// RW is the stated read and write access, RWUnstated when unstated.
	RW RW
	// Read and Write are the stated read and write (invoke) privileges.
	Read, Write datatype.Privilege
	// Fabric is the fabric scoping, FabricUnaware when the element is
	// fabric-unaware.
	Fabric FabricAccess
	// Timed requires a timed interaction ("T").
	Timed bool
}

// Readable mirrors Access.readable: everything but write-only.
func (a Access) Readable() bool { return a.RW != RWWrite }

// Writable mirrors Access.writable: "W", "RW" and "R[W]".
func (a Access) Writable() bool { return a.RW != RWUnstated && a.RW != RWRead }

// ReadPrivilege is the privilege a read needs: the stated one, View when
// none is stated (AccessControl.ts readLevel).
func (a Access) ReadPrivilege() datatype.Privilege {
	if a.Read == 0 {
		return datatype.PrivilegeView
	}
	return a.Read
}

// WritePrivilege is the privilege a write or an invoke needs: the stated
// one, Operate when none is stated (AccessControl.ts writeLevel).
func (a Access) WritePrivilege() datatype.Privilege {
	if a.Write == 0 {
		return datatype.PrivilegeOperate
	}
	return a.Write
}

// Quality is an element's effective quality flags, the fields of matter.js's
// Quality aspect (packages/model/src/aspects/Quality.ts).
type Quality struct {
	Nullable       bool // X
	NonVolatile    bool // N
	Fixed          bool // F
	Scene          bool // S
	Reportable     bool // P
	ChangesOmitted bool // C
	Singleton      bool // I
	Quieter        bool // Q
	LargeMessage   bool // L
	Diagnostics    bool // K
	Atomic         bool // T
}

// Bound is one side of a constraint, in one of three forms: a number
// (Int, also the zero value, and exact over the whole range of an int64,
// where a number inside an expression is a float64), the value of a sibling element (Ref, named
// as the constraint names it: "minMeasuredValue", or a member of its value,
// "holdTimeLimits.holdTimeMin"), or an expression over such values (Expr).
// A bound without a number — one that names what does not resolve —
// admits every value, as matter.js's does.
type Bound struct {
	Int  int64
	Ref  string
	Expr *BoundExpr
}

// IsInt reports whether the bound is a number.
func (b *Bound) IsInt() bool { return b != nil && b.Ref == "" && b.Expr == nil }

// BoundOp is what a node of a [BoundExpr] computes.
type BoundOp uint8

// The nodes of a bound's expression.
const (
	// BoundUnresolved has no number: a value stated in a unit the element's
	// type does not scale. The zero BoundOp is no node, and a definition with
	// one is refused.
	BoundUnresolved BoundOp = iota + 1
	// BoundNumber is Num.
	BoundNumber
	// BoundRef is the value Ref names, as [Bound.Ref].
	BoundRef
	// BoundAdd, BoundSub, BoundMul and BoundDiv compute their two operands;
	// they have a number when both have one.
	BoundAdd
	BoundSub
	BoundMul
	BoundDiv
	// BoundPow raises its first operand to its second; the sign stays
	// outside the power, so -2 and 62 are -(2^62).
	BoundPow
	// BoundMax and BoundMin choose among the operands that have a number.
	BoundMax
	BoundMin
)

// BoundExpr is the expression of a [Bound], a tree: numbers and references
// are its leaves. Written by script/clustergen; specserver.Elements computes
// it beside the values of the sibling attributes.
type BoundExpr struct {
	Op   BoundOp
	Num  float64
	Ref  string
	Args []BoundExpr
}

// Constraint is an element's effective constraint, the fields of matter.js's
// Constraint aspect: a single value, a range, a set ("in"), list entries,
// or several parts.
type Constraint struct {
	// Text is the constraint as matter.js prints it ("2 to 255").
	Text string
	// Desc marks a constraint the specification states in prose.
	Desc bool
	// Value, Min and Max bound the value — or, for a string, octet string
	// or list, its length.
	Value, Min, Max *Bound
	// In names the element whose entries the value must be one of.
	In string
	// CpMax bounds a string's codepoints beside its length ("max
	// 128{32}"); 0 states none. matter.js Constraint.cpMax
	// (packages/model/src/aspects/Constraint.ts:60 at 2fc8945be).
	CpMax int
	// Entry constrains each entry of a list.
	Entry *Constraint
	// Parts are alternatives ("0, 2 to 5").
	Parts []Constraint
}

// Kind is the encoded shape of a value.
type Kind uint8

// Value kinds, after matter.js's metatypes.
const (
	KindAny Kind = iota
	KindBool
	KindUint
	KindInt
	KindFloat32
	KindFloat64
	KindString
	KindBytes
	KindEnum
	KindBitmap
	KindStruct
	KindList
)

// Type describes a value: its declared name and the shape it encodes as.
type Type struct {
	// Name is the type the element states ("uint8", "percent",
	// "OperationModeEnum", "list").
	Name string
	// Kind is the encoded shape.
	Kind Kind
	// Bits is the width of an integer, enum or bitmap (8, 16, 24, 32, 40,
	// 48, 56 or 64).
	Bits int
	// Enum, Bitmap and Struct describe a named datatype.
	Enum   *Enum
	Bitmap *Bitmap
	Struct *Struct
	// Entry describes the entries of a list.
	Entry *Field
}

// Field is a member of a struct, a command or an event payload, or a list
// entry.
type Field struct {
	ID          uint32
	Name        string
	Type        Type
	Conformance schema.Conformance
	Quality     Quality
	Constraint  Constraint
	// FabricSensitive is access "S": the field is withheld from other
	// fabrics.
	FabricSensitive bool
	// Secret is matter.js's isSecret mark: the field's value is a key,
	// passcode or credential the module's logs never carry ([Redact]).
	// Written by script/clustergen from the snapshot's isSecret.
	Secret bool
	// Default is the default the definition states, nil for none.
	Default Default
	// Relaxed is the reference line of a relaxation: the server of this
	// module that serves the cluster judges the field's value itself, so
	// the definition's checks hold it to its type's width only — not to
	// its constraint, nor an enum to its values. matter.js relaxes a field
	// by extending its server's schema (constraint "none",
	// packages/node/src/behaviors/icd-management/IcdManagementServer.ts:58-75
	// at 2fc8945be); empty for a field held to the model. On a list's
	// [Type.Entry] it relaxes each entry, the list's own constraint
	// staying the model's. Written by script/clustergen from its
	// relaxation table (relaxed.go).
	Relaxed string
}

// held is the type and constraint the definition's checks hold a value of
// t under c to: t and c themselves, or — for a relaxed element — t's
// width alone (an enum read as an unsigned integer of its bits, no
// constraint).
func held(t Type, c Constraint, relaxed string) (Type, Constraint) {
	if relaxed == "" {
		return t, c
	}
	if t.Kind == KindEnum {
		t.Kind, t.Enum = KindUint, nil
	}
	return t, Constraint{}
}

// Mandatory mirrors ValueModel.mandatory (Conformance.isMandatory): the
// field must be present in a payload.
func (f *Field) Mandatory() bool { return f.Conformance.IsMandatory() }

// Default is the default an element's definition states: one of the types
// below, nil when it states none. The set is closed. A server starts an
// element with the value of its default; one of [ReferenceDefault] or
// [UnresolvedDefault] starts without a value, as an element without a
// default does, and the hand-written server gives it one.
type Default interface{ isDefault() }

type (
	// NumberDefault is a number, a temperature or percentage in the encoding
	// units of the element's type.
	NumberDefault float64
	// BoolDefault is a truth value.
	BoolDefault bool
	// StringDefault is a character string.
	StringDefault string
	// NullDefault is the null of a nullable element.
	NullDefault struct{}
	// EmptyListDefault is the empty list. A mandatory list field with this
	// default that a host leaves nil is patched to an empty list.
	EmptyListDefault struct{}
	// StructDefault is a struct built from the defaults of its fields: Value
	// is the generated struct.
	StructDefault struct{ Value any }
	// ReferenceDefault is the value of the sibling element Name, as the
	// Thermostat's user limits state their Abs counterparts.
	ReferenceDefault struct{ Name string }
	// UnresolvedDefault is a stated value of the kind Kind — octets or a
	// list with entries — that the definition does not carry.
	UnresolvedDefault struct{ Kind Kind }
)

func (NumberDefault) isDefault()     {}
func (BoolDefault) isDefault()       {}
func (StringDefault) isDefault()     {}
func (NullDefault) isDefault()       {}
func (EmptyListDefault) isDefault()  {}
func (StructDefault) isDefault()     {}
func (ReferenceDefault) isDefault()  {}
func (UnresolvedDefault) isDefault() {}

// EnumValue is one value of an enum.
type EnumValue struct {
	Value       uint64
	Name        string
	Conformance schema.Conformance
}

// EnumRange is a range of values an enum reserves as a whole, such as
// the manufacturer range 128..191 of ErrorStateEnum: a member that states
// no id but a constraint with a minimum and a maximum.
//
// Mirrors matter.js packages/model/src/models/FieldModel.ts:isEnumRange
// (a field without an id whose constraint has min and max, under an enum).
type EnumRange struct {
	Name        string
	Min, Max    uint64
	Conformance schema.Conformance
}

// Contains reports whether v lies in the range, both ends included.
func (r EnumRange) Contains(v uint64) bool { return v >= r.Min && v <= r.Max }

// Enum is an enum datatype.
type Enum struct {
	Name   string
	Bits   int
	Values []EnumValue
	// Ranges are the enum's range members; a value inside one is a
	// value of the enum.
	Ranges []EnumRange
}

// BitmapMember is one bit, or range of bits, of a bitmap.
type BitmapMember struct {
	Name string
	// Bit is the first bit; Width the number of bits (1 for a flag).
	Bit, Width  uint
	Conformance schema.Conformance
}

// Mask is the member's bits within the bitmap.
func (m BitmapMember) Mask() uint64 { return (uint64(1)<<m.Width - 1) << m.Bit }

// Bitmap is a bitmap datatype.
type Bitmap struct {
	Name    string
	Bits    int
	Members []BitmapMember
}

// Defined is the union of every member's bits; any other bit is reserved.
func (b *Bitmap) Defined() uint64 {
	var mask uint64
	for mi := range b.Members {
		mask |= b.Members[mi].Mask()
	}
	return mask
}

// Struct is a struct datatype.
type Struct struct {
	Name   string
	Fields []Field
}

// Attribute is a cluster attribute.
type Attribute struct {
	ID          datatype.AttributeID
	Name        string
	Type        Type
	Conformance schema.Conformance
	Access      Access
	Quality     Quality
	Constraint  Constraint
	Default     Default
	// Secret is matter.js's isSecret mark on the attribute itself, as
	// [Field.Secret]: its whole value is redacted in the module's logs.
	Secret bool
	// Relaxed is the reference line of a relaxation of the attribute's
	// written value, as [Field.Relaxed] for a field: the server judges it,
	// the definition holds it to its type's width only.
	Relaxed string
	// QuietInterval is the minimum time between two reports of a quieter
	// ("Q") attribute — written by script/clustergen from its table, one
	// second unless the cluster's server sets another; zero for an
	// attribute without the quality. specserver.Server throttles the attribute's
	// reports with it ([cluster.Quieter]), and a self-held server reads the
	// same number.
	QuietInterval time.Duration
	// Decode decodes a value of the attribute into the generated type —
	// for an attribute whose value is a struct (the struct) or a list of
	// structs (a [List]), TLV null nil for a nullable one; nil for any
	// other.
	Decode func(Node) (any, error)
}

// Writable mirrors AccessControl limits.writable: the access allows a
// write and the attribute is not fixed (quality "F").
func (a *Attribute) Writable() bool { return a.Access.Writable() && !a.Quality.Fixed }

// Direction is a command's direction.
type Direction uint8

// Command directions.
const (
	Request Direction = iota
	Response
)

// Command is a cluster command, a request or a response.
type Command struct {
	ID        datatype.CommandID
	Name      string
	Direction Direction
	// Response names the response command of a request, or "status" for
	// one answered with a status only; empty on a response.
	Response    string
	Conformance schema.Conformance
	Access      Access
	Fields      []Field
	// Check is how a request's fields are held to the model before the
	// server runs; the zero value holds them as matter.js's request schema
	// does.
	Check RequestCheck
	// Decode decodes the payload into the generated payload type. A
	// hand-written one returns that type — a value or a pointer to it —
	// also for an empty structure and with an error: the request gate and
	// the response check learn the form they judge a payload in from that
	// return, and a decoder that returns an untyped nil there leaves every
	// payload of the command unjudged.
	Decode func(Node) (any, error)
}

// RequestCheck is a server's departure from the request check matter.js
// applies before the server runs (requestTlv.validate,
// packages/protocol/src/action/server/CommandInvokeResponse.ts:480-494,
// and the model's validation, packages/node/src/node/integration/
// ProtocolService.ts:664-698, at 2fc8945be). Written by script/clustergen
// from its relaxation table.
type RequestCheck struct {
	// Refusal is the status a request the definition refuses answers in
	// place of the schema's own — every error of its request, the
	// decoder's and the gate's; zero keeps the schema's. matter.js's
	// Supervision onValidationError, which answers errors[0]
	// (ProtocolService.ts:686-687 at 2fc8945be), and whose command skips the
	// request schema's own check (modelValidatedCommands,
	// CommandInvokeResponse.ts:323, :365 at 2fc8945be).
	Refusal contract.Status
	// Ref is the reference line of the departure.
	Ref string
}

// DecodeRequest decodes a request payload through the command's decoder
// and answers a refused payload with [RequestCheck.Refusal] where the
// command states one. Every request of a cluster with a generated
// definition is decoded through it, before the server runs.
func (c *Command) DecodeRequest(n Node) (any, error) {
	fields, err := c.Decode(n)
	if err == nil || c.Check.Refusal == 0 {
		return fields, err
	}
	if fe, ok := errors.AsType[*FieldError](err); ok {
		return nil, &FieldError{Status: c.Check.Refusal, Msg: fe.Msg, class: fe.class}
	}
	return fields, err
}

// Priority is an event priority.
type Priority uint8

// Event priorities, as matter.js's EventElement.Priority.
const (
	PriorityDebug Priority = iota
	PriorityInfo
	PriorityCritical
	// PriorityUnstated is the priority of an event whose source states none,
	// as a vendor cluster's may. It is no priority of the
	// wire: a definition with it is refused for a server that has the event
	// (specserver.ErrUnstated).
	PriorityUnstated
)

// Event is a cluster event.
type Event struct {
	ID          datatype.EventID
	Name        string
	Priority    Priority
	Conformance schema.Conformance
	Access      Access
	Fields      []Field
	// Decode decodes the payload into the generated payload type.
	Decode func(Node) (any, error)
}

// Feature is a FeatureMap bit.
type Feature struct {
	// Name is the specification's short name ("PRSCONST"), the name a
	// conformance expression states.
	Name string
	// Title is the long name ("ConstantPressure").
	Title       string
	Bit         uint
	Conformance schema.Conformance
}

// WithheldFeature is a feature of a Matter version the module does not serve,
// with the reason.
type WithheldFeature struct {
	// Name is the specification's short name, as [Feature].Name.
	Name   string
	Bit    uint
	Reason string
}

// Mask is the feature's FeatureMap bit.
func (f WithheldFeature) Mask() uint32 { return 1 << f.Bit }

// Mask is the feature's FeatureMap bit.
func (f Feature) Mask() uint32 { return 1 << f.Bit }

// FeatureBit is a generated cluster's Feature type (onoff.Feature and
// every other package's): one or more FeatureMap bits of that cluster. A
// question about a cluster's feature selection takes one, so the feature
// is named by the generated constant, not by a string.
type FeatureBit interface {
	// FeatureMask is the FeatureMap bits.
	FeatureMask() uint32
	// FeatureCluster is the cluster the bits belong to.
	FeatureCluster() datatype.ClusterID
}

// Cluster is a generated cluster definition.
type Cluster struct {
	ID   datatype.ClusterID
	Name string
	// Revision is the cluster's revision, 0 when the definition's source
	// states none, as a vendor cluster's may.
	Revision uint16
	// Base names the cluster this one derives from ("ModeBase"), empty
	// for a cluster that derives from none.
	Base     string
	Features []Feature
	// Withheld are the features the version has and the module does not
	// serve, in a version in preview (ADR 0039 decision 8). They are no part
	// of the definition otherwise: a selection that has one is refused with
	// the reason ([ErrFeatureWithheld]).
	Withheld   []WithheldFeature
	Attributes []Attribute
	Commands   []Command
	Events     []Event
}

// Attribute returns the attribute with id, or nil.
func (c *Cluster) Attribute(id datatype.AttributeID) *Attribute {
	for i := range c.Attributes {
		if c.Attributes[i].ID == id {
			return &c.Attributes[i]
		}
	}
	return nil
}

// AttributeByName returns the attribute named name — matter.js's name or
// the camelCase property name a constraint states ("minMeasuredValue") —
// or nil. The match ignores case: camelize lower-cases a leading acronym
// ("PIROccupiedToUnoccupiedDelay" is "pirOccupiedToUnoccupiedDelay"), and
// no cluster has two attributes whose names differ in case only.
func (c *Cluster) AttributeByName(name string) *Attribute {
	for i := range c.Attributes {
		if a := &c.Attributes[i]; strings.EqualFold(a.Name, name) {
			return a
		}
	}
	return nil
}

// Command returns the command with id and direction, or nil.
func (c *Cluster) Command(id datatype.CommandID, dir Direction) *Command {
	for i := range c.Commands {
		if cmd := &c.Commands[i]; cmd.ID == id && cmd.Direction == dir {
			return cmd
		}
	}
	return nil
}

// CommandByName returns the command named name, or nil.
func (c *Cluster) CommandByName(name string) *Command {
	for i := range c.Commands {
		if c.Commands[i].Name == name {
			return &c.Commands[i]
		}
	}
	return nil
}

// Event returns the event with id, or nil.
func (c *Cluster) Event(id datatype.EventID) *Event {
	for i := range c.Events {
		if c.Events[i].ID == id {
			return &c.Events[i]
		}
	}
	return nil
}

// Feature returns the feature named name (short name or title), or nil.
func (c *Cluster) Feature(name string) *Feature {
	for i := range c.Features {
		if f := &c.Features[i]; f.Name == name || f.Title == name {
			return f
		}
	}
	return nil
}

// FeatureMask is the union of every defined feature bit.
func (c *Cluster) FeatureMask() uint32 {
	var mask uint32
	for fi := range c.Features {
		mask |= c.Features[fi].Mask()
	}
	return mask
}
