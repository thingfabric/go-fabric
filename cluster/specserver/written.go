// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver

import (
	"reflect"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// The check of a controller's written value against the definition, which
// the dispatcher makes before any server runs (owner decision 64): what
// matter.js validates when the written value enters the behavior's state
// (packages/node/src/behavior/state/managed/values/StructManager.ts:278-298
// at effbe2151, the model's ValueValidator), for every server whose cluster has
// a generated definition, the hand-written ones included.

// DefinitionFormer is implemented by a hand-written Go type that carries a
// definition struct but cannot say, field by field, whether an optional
// field is present — a zero value stands for an absent one. The
// definition's checks read DefinitionForm, a value whose Go fields say so
// (the generated struct, a nil pointer for an absent field), in place of
// the type's own fields; without it a field left out would be judged as
// present with the value 0.
type DefinitionFormer interface {
	DefinitionForm() any
}

// definitionField returns the Go field of the struct value rv that holds
// the definition field name, by the generated name; the zero Value when
// rv's type has none. A value the checks read is the generated struct, or
// the generated form a [DefinitionFormer] gives (owner decision of
// 2026-12-10, review finding #39, ADR 0013 amendment).
func definitionField(rv reflect.Value, name string) reflect.Value {
	return rv.FieldByName(goFieldName(name))
}

// CheckWrite holds a controller's written value of attrID to the
// definition def under the feature selection features, before any server
// runs: its type, nullability and constraint (peers resolve the attributes
// a constraint names), an enum's supported values, a bitmap's defined bits,
// an "in" constraint and the conformance of a struct's fields — the checks
// [Elements.ValidateWrite] and [Server.MatterWrite] make, with the
// attribute's relaxation ([spec.Attribute.Relaxed]). The FabricIndex field of a
// written struct is the accessing fabric's, which the server assigns
// (matter.js packages/protocol/src/action/server/AttributeWriteResponse.ts:477-483
// at effbe2151 injects it before validation), and is not judged. Whether the
// attribute is served and writable is the dispatcher's to answer first; an
// attribute def does not define, or a value the definition did not decode
// (a raw [spec.Node]), is not judged. A refusal is a [spec.StatusError] with
// CONSTRAINT_ERROR.
func CheckWrite(def *spec.Cluster, features uint32, attrID datatype.AttributeID, value any, peers Siblings) error {
	a := def.Attribute(attrID)
	if a == nil {
		return nil
	}
	if _, raw := value.(spec.Node); raw {
		return nil
	}
	i := &Elements{def: def, features: features}
	t, c := held(a.Type, a.Constraint, a.Relaxed)
	v := specbase.Underlying(value)
	if _, err := i.checkValueIn(a.Name, t, a.Quality.Nullable, c, v, peers, nameScope{peers: peers, written: true}); err != nil {
		return err
	}
	if c.In != "" && v != nil && !i.inPeer(c.In, v, peers) {
		return spec.Errorf(contract.StatusConstraintError, "%s: %s %v is not one of the values allowed by %q", def.Name, a.Name, v, a.Constraint.Text)
	}
	if v == nil {
		return nil
	}
	_, err := i.checkValueIn(a.Name, t, a.Quality.Nullable, c, v, peers, nameScope{peers: peers, conformance: true, enums: true, written: true})
	return err
}
