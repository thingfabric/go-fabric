// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import "reflect"

// samePort reports whether a and b are the same port, for an attach that
// is made once and repeated as a no-op. Two interface values compare
// equal only when their dynamic types are equal and comparable; a port of
// a type that is not comparable — a struct with a func, slice or map
// field — is never the same as another value, so a second attach of one
// is refused as another port instead of panicking on the comparison
// (wave v0.36.0, Fable W6 R1).
func samePort(a, b any) bool {
	ta := reflect.TypeOf(a)
	if ta == nil || ta != reflect.TypeOf(b) || !ta.Comparable() {
		return false
	}
	return a == b
}
