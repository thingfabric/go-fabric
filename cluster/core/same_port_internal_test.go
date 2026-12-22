// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import "testing"

// portWithInterfaceField is comparable as a type; whether two of its
// values compare depends on what the interface field holds.
type portWithInterfaceField struct {
	v any
}

// TestSamePortAsksTheValuesNotTheType (Fable W7 C6 R1'): a port of a
// comparable struct type whose interface field holds a slice is never the
// same as another value — refused instead of panicking — while the same
// type holding comparable values still compares.
func TestSamePortAsksTheValuesNotTheType(t *testing.T) {
	t.Parallel()
	slice := portWithInterfaceField{v: []int{1}}
	if samePort(slice, slice) {
		t.Fatal("a value holding a slice was the same port")
	}
	if samePort(slice, portWithInterfaceField{v: 1}) || samePort(portWithInterfaceField{v: 1}, slice) {
		t.Fatal("a value holding a slice matched another value")
	}
	if !samePort(portWithInterfaceField{v: 1}, portWithInterfaceField{v: 1}) {
		t.Fatal("two equal comparable values were not the same port")
	}
	if samePort(portWithInterfaceField{v: 1}, portWithInterfaceField{v: 2}) {
		t.Fatal("two different values were the same port")
	}
	if !samePort(portWithInterfaceField{}, portWithInterfaceField{}) {
		t.Fatal("two values with a nil interface field were not the same port")
	}
	if samePort(nil, nil) {
		t.Fatal("nil was a port")
	}
}
