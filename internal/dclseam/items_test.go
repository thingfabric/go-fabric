// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dclseam

import "testing"

// TestItemsWithin: the elements of every array of a text count together, and
// what stands in a string, an object's members and the text around count none.
func TestItemsWithin(t *testing.T) {
	t.Parallel()
	for body, items := range map[string]int{
		``: 0, `{}`: 0, `[]`: 0, "[ \n]": 0, `{"a":1,"b":2}`: 0,
		`[1]`: 1, `[{},{},{}]`: 3, `[ null , null ]`: 2,
		`{"certs":[{"a":1,"b":[1,2]},{}],"x":[3]}`: 5,
		`[[],[]]`:                 2,
		`["],[","a\",[",{"b":3}]`: 3,
		`{"a":"[1,2,3]"}`:         0,
		`]]},,`:                   0, // no JSON: no fault either
		`["unterminated\`:         1,
	} {
		if !ItemsWithin([]byte(body), items) || items > 0 && ItemsWithin([]byte(body), items-1) {
			t.Errorf("%s: not %d items", body, items)
		}
	}
}
