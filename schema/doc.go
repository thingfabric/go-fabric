// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package schema exposes typed Go lookups for Matter cluster and device-type
// metadata extracted from matter.js HEAD. The primary data lives in the
// generated files (clusters.go, devicetypes.go, the *_gen.go files), one
// complete table per served Matter version and fact, held once when versions
// state it alike. The lookups are methods of the version's [VersionProfile];
// there is none without a version.
//
// Source of truth: parity/schema.json — the same embedded snapshot every
// parity test in this module reads, extracted from a matter.js HEAD checkout
// by script/extract-from-matter-js.ts (usage block at the end of that file).
// Refreshing the snapshot is a deliberate, manual step: a revision bump can
// carry attribute, constraint and command changes that need review.
//
// After updating the snapshot, regenerate the Go code:
//
//	go generate ./schema/...
//
// Mirrors matter.js HEAD `packages/model/src/standard/elements/*.element.ts`.
package schema

//go:generate go run ../script/generate_matter_schema.go
