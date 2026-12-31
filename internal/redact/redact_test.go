// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package redact

import (
	"bytes"
	"testing"
)

// TestValues: every value of four characters or more is replaced, the longest
// that stands at a place, and shorter ones are left.
func TestValues(t *testing.T) {
	t.Parallel()
	r := Values([]string{"", "abc", "20202021", "20202021-home"})
	if got, want := r.Replace("abc 20202021 20202021-home"), "abc [redacted] [redacted]"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got := Values(nil).Replace("as it is"); got != "as it is" {
		t.Errorf("%q", got)
	}
}

// TestCommissioning: what a device was given is replaced in each of its forms.
func TestCommissioning(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0xAB, 0x4D}, 8)
	dataset := append([]byte{0x05, 16}, key...)
	r := Values(Commissioning(1234567, "home sweet", dataset))
	for _, text := range []string{
		"1234567", "01234567", "home sweet",
		"0510ab4dab4dab4dab4dab4dab4dab4dab4d", "AB4DAB4DAB4DAB4DAB4DAB4DAB4DAB4D", string(key), string(dataset),
	} {
		if got := r.Replace("<" + text + ">"); got != "<[redacted]>" {
			t.Errorf("%q became %q", text, got)
		}
	}
}
