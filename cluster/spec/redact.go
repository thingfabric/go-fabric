// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/model/src/logic/SecretRedaction.ts (matter.js) — pin lifts are followed function by function.

package spec

import "thingfabric.dev/go-fabric/tlv"

// Secret redaction removes the values the model marks secret ([Field.Secret],
// [Attribute.Secret]) from a value before the module logs it. It mirrors
// matter.js's SecretRedaction namespace:
// matter.js packages/model/src/logic/SecretRedaction.ts:17-147 at effbe2151
// with one difference: matter.js turns it off when Logger.redactSecrets is
// false, by default true
// (matter.js packages/general/src/log/Logger.ts:80-88 at effbe2151);
// this module has no such switch, a marked secret never reaches its logs.
//
// The value is the TLV form, a [Node], walked by the model: a struct's
// members by field id (a child's context tag), a list's entries by
// [Type.Entry]. A Go value reaches it encoded and read back
// ([ReadElement]), so a server's own Go type is redacted by its wire form,
// not by the names of its Go fields.

// redactedText replaces each secret value.
// Mirrors matter.js packages/model/src/logic/SecretRedaction.ts:21 at effbe2151 (PLACEHOLDER).
const redactedText = "(redacted)"

// Redact returns n with every value model marks secret replaced by the text
// "(redacted)", a UTF-8 string under the replaced element's tag. A null stays
// null, whether secret or not; a member the model does not define stays as it
// is. Only the structs and lists around a secret are copied; the result
// shares the rest with n, and is n itself when [ContainsSecret] finds nothing
// to hide or model is nil.
//
// Redact fails closed on a shape the model does not describe: a list or
// struct that holds a secret, whose node is another type than its model
// (a struct read as a TLV list, a list as a structure, either as a
// scalar), is replaced whole by "(redacted)" under its tag. This is ahead
// of matter.js, whose redactValue returns the value unchanged for an
// array model whose value is not an array and for an object model whose
// value is not a plain object (matter.js
// packages/model/src/logic/SecretRedaction.ts:107-108, :114-115 at
// effbe2151): a value whose shape the model cannot walk may hold the
// secret anywhere (review II, R2-C2-sec-1303, owner decision 525).
//
// Mirrors matter.js packages/model/src/logic/SecretRedaction.ts:32-37 at effbe2151
// (redact), without the Logger.redactSecrets switch.
func Redact(model *Field, n Node) Node {
	return redactWith(model, n, nil)
}

// RedactAlso is [Redact] with every field also reports secret redacted
// beside the model's own marks: a module's own list of values its
// diagnostics never keep that matter.js does not mark isSecret, such as
// an OTA update token or an SDP. A nil also is [Redact].
func RedactAlso(model *Field, n Node, also func(*Field) bool) Node {
	return redactWith(model, n, also)
}

// The walk is plain functions with also threaded through — also, when
// set, marks further fields secret beside the model's own marks.

// redactWith is [RedactAlso].
func redactWith(model *Field, n Node, also func(*Field) bool) Node {
	if model == nil || !containsSecret(model, also) {
		return n
	}
	return redactValue(model, n, also)
}

// isSecret reports whether f is secret: the model's mark or also's.
func isSecret(f *Field, also func(*Field) bool) bool {
	return f.Secret || (also != nil && also(f))
}

// containsSecret is [ContainsSecret] with also's marks.
func containsSecret(f *Field, also func(*Field) bool) bool {
	if f == nil {
		return false
	}
	return searchSecret(f, map[*Struct]bool{}, also)
}

// RedactEntry is [Redact] for the entries of a chunked list write, which
// carry no list around them: a secret list hides each of them but null, any
// other leaves them to its entry model.
//
// Mirrors matter.js packages/model/src/logic/SecretRedaction.ts:43-48 at effbe2151
// (redactEntry), without the Logger.redactSecrets switch.
func RedactEntry(list *Field, entry Node) Node {
	if list == nil {
		return entry
	}
	if list.Secret && !isNull(entry) {
		return redactedNode(entry.El.Tag)
	}
	return redactWith(list.Type.Entry, entry, nil)
}

// ContainsSecret reports whether model, or any member of it at any depth —
// a list's entry, a struct's fields — is secret. A self-referencing struct
// is searched once.
//
// Mirrors matter.js packages/model/src/logic/SecretRedaction.ts:66-89 at effbe2151
// (containsSecret, searchSecret), without its per-model cache, and
// matter.js packages/model/src/logic/SecretRedaction.ts:135-146 at effbe2151
// (childModelsOf).
func ContainsSecret(model *Field) bool {
	return containsSecret(model, nil)
}

func searchSecret(f *Field, visiting map[*Struct]bool, also func(*Field) bool) bool {
	if isSecret(f, also) {
		return true
	}
	switch f.Type.Kind {
	case KindList:
		return f.Type.Entry != nil && searchSecret(f.Type.Entry, visiting, also)
	case KindStruct:
		s := f.Type.Struct
		if s == nil || visiting[s] {
			return false
		}
		visiting[s] = true
		for i := range s.Fields {
			if searchSecret(&s.Fields[i], visiting, also) {
				return true
			}
		}
	default:
	}
	return false
}

// redactValue redacts n by f: null first, then the mark, then the walk.
// Mirrors matter.js packages/model/src/logic/SecretRedaction.ts:91-122 at effbe2151
// (redactValue), except that a secret-bearing node of another type than
// its model is redacted whole ([Redact]).
func redactValue(f *Field, n Node, also func(*Field) bool) Node {
	if isNull(n) {
		return n
	}
	if isSecret(f, also) {
		return redactedNode(n.El.Tag)
	}
	if !containsSecret(f, also) {
		return n
	}
	switch f.Type.Kind {
	case KindList:
		if n.El.Type != tlv.TypeArray {
			return redactedNode(n.El.Tag)
		}
		out := Node{El: n.El, Children: make([]Node, len(n.Children))}
		for i, c := range n.Children {
			out.Children[i] = redactValue(f.Type.Entry, c, also)
		}
		return out
	case KindStruct:
		if n.El.Type != tlv.TypeStructure {
			return redactedNode(n.El.Tag)
		}
		return redactMembers(f.Type.Struct, n, also)
	default:
		return n
	}
}

// redactMembers is a copy of the struct n with each member the model
// defines redacted by its model, matched by field id.
// Mirrors matter.js packages/model/src/logic/SecretRedaction.ts:124-133 at effbe2151
// (redactProperties); a member the model does not define is kept.
func redactMembers(s *Struct, n Node, also func(*Field) bool) Node {
	out := Node{El: n.El, Children: make([]Node, len(n.Children))}
	for i, c := range n.Children {
		out.Children[i] = c
		if c.El.Tag.Kind != tlv.TagKindContext {
			continue
		}
		for fi := range s.Fields {
			if s.Fields[fi].ID == c.El.Tag.Number {
				out.Children[i] = redactValue(&s.Fields[fi], c, also)
				break
			}
		}
	}
	return out
}

func redactedNode(tag tlv.Tag) Node {
	return Node{El: tlv.Element{Tag: tag, Type: tlv.TypeUTF8Str1, String: redactedText}}
}
