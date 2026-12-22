// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// package cluster whitebox tests for the DataVersionTracker alias.
//
// The wrap-around branch test (which requires access to the unexported
// atomic field) moved to pkg/hmtypes/dataversion_internal_test.go
// alongside the concrete type. This file retains package-internal
// compilation coverage for the alias declaration.
package cluster
