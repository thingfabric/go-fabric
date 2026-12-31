// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dclseam

// MaxAnswerItems bounds the items of a listing of the ledger, and with
// [ItemsWithin] the elements all arrays of one answer hold together.
const MaxAnswerItems = 1 << 16

// ItemsWithin reports whether the arrays of the JSON text body hold at most
// limit elements together, those of nested arrays included. It decodes
// nothing: an element of two or three wire bytes ("{},") can decode to a whole
// struct, so the count is taken before anything is allocated for one. Of a text
// that is not JSON it says nothing; the decoder refuses that.
func ItemsWithin(body []byte, limit int) bool {
	items := 0
	arrays := []bool{} // one entry for each open bracket, true for an array
	first := false     // an array has just opened: the next value is its first element
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		if c == ',' && len(arrays) > 0 && arrays[len(arrays)-1] || first && c != ']' {
			items++
		}
		first = false
		switch c {
		case '"':
			for i++; i < len(body) && body[i] != '"'; i++ {
				if body[i] == '\\' {
					i++
				}
			}
		case '[', '{':
			arrays = append(arrays, c == '[')
			first = c == '['
		case ']', '}':
			if len(arrays) > 0 {
				arrays = arrays[:len(arrays)-1]
			}
		}
		if items > limit {
			return false
		}
	}
	return true
}
