// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package parity provides the matter.js HEAD schema snapshot to all
// matter-side parity tests in one embed location. Mirrors matter.js
// HEAD `packages/model/src/standard/elements/*.element.ts`.
//
// schema.json is the single copy of the extract in this module: the parity
// tests read it through SchemaJSON, and script/generate_matter_schema.go
// reads the same file to emit package schema's typed maps. Refresh it with
// script/extract-from-matter-js.ts (usage block at the end of that file),
// then run `go generate ./schema/...` — a snapshot refreshed without that
// second step leaves the generated revision maps describing the old extract,
// which schema.SchemaSnapshotSHA256 is there to catch.
//
// Where an order is part of the data, the snapshot states it in a field of
// its own rather than leaving it to the order of an array: each cluster's
// "attributeOrder" lists its attribute ids in the order a matter.js server
// walks them for a wildcard read — the order matter.js's Scope.membersOf
// yields the cluster model's members, the global attributes the cluster
// does not define appended after its own — and the top-level
// "globalAttributeOrder" is that order for a cluster model that defines
// no attribute (script/extract-from-matter-js.ts, "Order layer"). A
// cluster's "attributes" array is sorted by id and carries no order.
//
// A host application may pin its own expected copy of these bytes to keep an
// unintended schema change from arriving silently in a dependency bump; the
// pin belongs to that repository, not here.
package parity

import _ "embed"

//go:generate go run ../script/customsnapshot -root ..

//go:embed schema.json
var schemaJSON []byte

//go:embed custom.json
var customJSON []byte

// SchemaJSON returns the matter.js HEAD schema snapshot as raw JSON
// bytes. Callers (parity_matterjs_test.go in cluster + model packages)
// unmarshal into their local cluster/devicetype struct shapes.
func SchemaJSON() []byte {
	return append([]byte(nil), schemaJSON...) // defensive copy
}

// CustomJSON returns the snapshot of the cluster definitions the module ships
// for clusters outside the Matter model (cluster/custom), as raw JSON bytes:
//
//	{"sources":  [{"name", "repository", "commit", "licence"}],
//	 "clusters": [{…, "origin", "class", "source": {"name", "path", "lines"}}],
//	 "extensions": [{"id", "name", "attributes", "commands", "datatypes", "source"}]}
//
// A cluster has the form of an entry of [SchemaJSON]'s "clusters" and names
// the source it was read from. "origin" is "definition" for a cluster whose
// definition is written by hand and "extract" for one read from the source's
// model; "class" is "vendor", "test" for the test vendors' ids (0xFFF1 to
// 0xFFF4) or "draft" for an id without a vendor. Its attributes are those the
// source states: no global attribute and no "attributeOrder". What the source
// does not state is absent — "revision", "featureMap", an element's access, an
// event's priority — and never a default. An extension is what the source adds
// to the standard cluster of that id. No id here, of a cluster or of an added
// element, is one of SchemaJSON's. The file is written by script/customsnapshot;
// schema.CustomSnapshotSHA256 is its digest.
func CustomJSON() []byte {
	return append([]byte(nil), customJSON...) // defensive copy
}
