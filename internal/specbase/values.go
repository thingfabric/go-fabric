// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specbase

import "thingfabric.dev/go-fabric/datatype"

// Values is a set of attribute values in their stored form, keyed by
// attribute id: the map form of a cluster/specserver Patch, for the
// module's own servers, tests and facade, which build a change from ids
// they hold rather than through a cluster's generated Patch. A host sets
// attributes through the generated Patch; this type is module-internal so
// the untyped map does not return to the host's API (ADR 0025 principle
// 2, wave v0.36.0 A56).
type Values map[datatype.AttributeID]any

// AttributeValues implements cluster/specserver.Patch: v itself.
func (v Values) AttributeValues() map[datatype.AttributeID]any { return v }
