// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/tlv"
)

// TestDecodersRefuseAMemberOfAnotherType: every member of every CASE message
// and encrypted payload is refused when it arrives as an element of another
// type — a string or a container in place of octets, octets in place of a
// number or a structure — also when its length would fit. A message's own
// refusals are ErrSessionState; an encrypted payload's are not.
func TestDecodersRefuseAMemberOfAnotherType(t *testing.T) {
	t.Parallel()
	type member struct {
		tag  uint8
		size int // of an octet string, 0 for the session id, -1 for the session parameters
	}
	messages := map[string]struct {
		decode  func([]byte) error
		state   bool
		members []member
	}{
		"Sigma1":        {func(b []byte) error { _, err := UnmarshalSigma1(b); return err }, true, []member{{1, 32}, {2, 0}, {3, 32}, {4, 65}, {5, -1}, {6, 16}, {7, 16}}},
		"Sigma2":        {func(b []byte) error { _, err := UnmarshalSigma2(b); return err }, true, []member{{1, 32}, {2, 0}, {3, 65}, {4, 20}, {5, -1}}},
		"Sigma2_Resume": {func(b []byte) error { _, err := UnmarshalSigma2Resume(b); return err }, true, []member{{1, 16}, {2, 16}, {3, 0}, {4, -1}}},
		"Sigma3":        {func(b []byte) error { _, err := UnmarshalSigma3(b); return err }, true, []member{{1, 20}}},
		"TBE2":          {func(b []byte) error { _, err := unmarshalTBE2(b); return err }, false, []member{{1, 20}, {2, 20}, {3, 64}, {4, 16}}},
		"TBE3":          {func(b []byte) error { _, err := unmarshalTBE3(b); return err }, false, []member{{1, 20}, {2, 20}, {3, 64}}},
	}
	right := func(e *tlv.Encoder, m member) {
		switch m.size {
		case 0:
			e.PutUint(tlv.ContextTag(m.tag), 7)
		case -1:
			e.StartStruct(tlv.ContextTag(m.tag))
			_ = e.EndContainer()
		default:
			e.PutOctets(tlv.ContextTag(m.tag), bytes.Repeat([]byte{4}, m.size))
		}
	}
	wrong := map[string]func(e *tlv.Encoder, m member){
		"text":      func(e *tlv.Encoder, m member) { e.PutUTF8(tlv.ContextTag(m.tag), strings.Repeat("x", max(m.size, 1))) },
		"boolean":   func(e *tlv.Encoder, m member) { e.PutBool(tlv.ContextTag(m.tag), true) },
		"null":      func(e *tlv.Encoder, m member) { e.PutNull(tlv.ContextTag(m.tag)) },
		"signed":    func(e *tlv.Encoder, m member) { e.PutInt(tlv.ContextTag(m.tag), 7) },
		"an array":  func(e *tlv.Encoder, m member) { e.StartArray(tlv.ContextTag(m.tag)); _ = e.EndContainer() },
		"the other": func(e *tlv.Encoder, m member) { right(e, member{m.tag, map[bool]int{true: 0, false: 16}[m.size > 0]}) },
	}
	for name, msg := range messages {
		encode := func(at int, put func(e *tlv.Encoder, m member)) []byte {
			e := tlv.NewEncoder()
			e.StartStruct(tlv.AnonymousTag())
			for i, m := range msg.members {
				if i == at {
					put(e, m)
				} else {
					right(e, m)
				}
			}
			// A member of a later version is skipped, a container included.
			e.StartStruct(tlv.ContextTag(200))
			e.StartArray(tlv.ContextTag(1))
			_ = e.EndContainer()
			_ = e.EndContainer()
			_ = e.EndContainer()
			b, err := e.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		if err := msg.decode(encode(-1, nil)); err != nil {
			t.Fatalf("%s: the well-formed message is refused: %v", name, err)
		}
		for i, m := range msg.members {
			for kind, put := range wrong {
				err := msg.decode(encode(i, put))
				if err == nil || errors.Is(err, ErrSessionState) != msg.state {
					t.Errorf("%s: member %d as %s: %v", name, m.tag, kind, err)
				}
			}
		}
	}
}
