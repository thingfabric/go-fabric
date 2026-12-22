// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fixture is the assertcheck guard's negative case.
package fixture

// Probe finds a capability by an anonymous interface twice (flagged), the
// error chain's Unwrap and a package-internal method once each (not).
func Probe(port any, err error) int {
	n := 0
	if f, ok := port.(interface{ Flush() error }); ok {
		_ = f.Flush()
		n++
	}
	switch port.(type) {
	case interface{ Size() int }:
		n++
	case interface{ internal() }:
		n++
	}
	if _, ok := err.(interface{ Unwrap() error }); ok {
		n++
	}
	return n
}
