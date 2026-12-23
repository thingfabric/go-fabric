// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package modeselect is the generated definition of the Matter ModeSelect
// cluster (definition_gen.go, server_gen.go). The list and label bounds a
// host trimming its modes needs are the definition's constraints:
// Definition.Attribute(AttrSupportedModes).Constraint.Max ("max 255"
// entries) and ModeOptionStructDef's Label ("max 64" UTF-8 bytes) and
// SemanticTags ("max 64" entries). They are not applied by the server or
// the encoder — matter.js trims nothing either; its validator refuses an
// out-of-bounds value with a ConstraintError
// (packages/node/src/behavior/state/validation/constraint.ts). A list
// returned past them goes on the wire as given.
package modeselect
