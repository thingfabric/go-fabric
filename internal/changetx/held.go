// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !race

package changetx

import "sync"

// assertHeld checks nothing without the race detector (held_race.go).
func assertHeld(sync.Locker) {}
