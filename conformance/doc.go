// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package conformance houses the Matter conformance suite for
// go-fabric — golden-vector regression tests and load tests.
//
// Two layers:
//
//   - **Golden vectors** (vectors.go + *_vectors_test.go): fixed
//     byte-arrays the bridge must round-trip. These act as
//     spec-anchored regression detectors — drift in a wire codec
//     fails a known-good payload deterministically. Run on every PR.
//
//   - **Load tests** (load_test.go): drive the endpoint assembler /
//     subscription engine at the largest fleet shapes the bridge
//     supports (~600 bridged endpoints across multiple centrals).
//     Run nightly; failure indicates an O(n^2) regression worth
//     investigating before release.
//
// The runs against chip-tool are internal/chiptool's.
//
// The HA Matter Server / Apple Home / Google Home smoke tests are
// manual — they require dedicated hardware (an iOS / Android device,
// a Home Hub) and live in [notes/reference/matter-conformance.md] as a release
// checklist rather than executable Go tests.
//
// This package is the conformance suite, not the conformance engine: what
// evaluates a Matter conformance expression — whether an element is
// mandatory, optional or disallowed under a feature selection — is
// cluster/spec (conformance.go, field_conformance.go).
package conformance
