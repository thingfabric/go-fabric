// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package setup

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// draws is a random source that yields values, then ends.
func draws(values ...uint32) *bytes.Reader {
	var b []byte
	for _, v := range values {
		b = binary.BigEndian.AppendUint32(b, v)
	}
	return bytes.NewReader(b)
}

// TestRandomPasscodeRejects: a candidate past the bound or on the list of
// forbidden passcodes is drawn again, not reduced into the range; the bits
// above the 27 of a candidate do not count.
func TestRandomPasscodeRejects(t *testing.T) {
	t.Parallel()
	const next = 20202021
	for _, v := range []uint32{
		0, 99999999, 100000000, 1<<27 - 1,
		11111111, 22222222, 33333333, 44444444, 55555555, 66666666, 77777777, 88888888,
		12345678, 87654321,
	} {
		if got, err := RandomPasscode(draws(v, next)); err != nil || got != next {
			t.Errorf("draw %d, %d: passcode %d, %v; want the second", v, next, got, err)
		}
	}
	for _, v := range []uint32{1, 99999998} {
		for _, high := range []uint32{0, 31 << 27} {
			if got, err := RandomPasscode(draws(v|high, next)); err != nil || got != v {
				t.Errorf("draw %#x: passcode %d, %v; want %d", v|high, got, err, v)
			}
		}
	}
	if got, err := RandomPasscode(draws(0, 0)); err == nil {
		t.Errorf("passcode %d from a source that ended", got)
	}
	if got, err := RandomPasscode(draws(make([]uint32, maxPasscodeDraws+1)...)); err == nil {
		t.Errorf("passcode %d from a source of zeros", got)
	}
}
