// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

// mustServer is the server a constructor returns, for a test whose
// configuration the constructor accepts: a refusal panics, failing the test.
func mustServer[T any](srv T, err error) T {
	if err != nil {
		panic(err)
	}
	return srv
}
