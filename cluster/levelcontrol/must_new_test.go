// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

// mustNew returns v, and panics on err: a constructor of a fixture
// whose configuration is the test's own and cannot be refused.
func mustNew[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
