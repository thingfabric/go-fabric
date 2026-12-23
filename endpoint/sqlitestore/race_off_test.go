//go:build !race

// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlitestore_test

// raceEnabled reports a -race build (see TestFullTableIsExhausted).
const raceEnabled = false
