// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/tlv"
)

// TestCommandPathDecodesIntoItsType: a CommandPathIB decodes into the path
// type it is — a ConcreteCommandPath when it names its endpoint, a
// WildcardCommandPath when it does not — and one without its cluster or
// its command is refused by the decoder, so no caller ever holds a path
// that lacks them (review #104).
func TestCommandPathDecodesIntoItsType(t *testing.T) {
	t.Parallel()
	ib := func(fields ...[2]uint64) []byte {
		enc := tlv.NewEncoder()
		enc.StartList(tlv.AnonymousTag())
		for _, f := range fields {
			enc.PutUint(tlv.ContextTag(uint8(f[0])), f[1])
		}
		_ = enc.EndContainer()
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	decode := func(b []byte) (CommandPath, error) { return UnmarshalCommandPathTLV(tlv.NewDecoder(b)) }

	got, err := decode(ib([2]uint64{0, 3}, [2]uint64{1, 6}, [2]uint64{2, 2}))
	if c, ok := got.(ConcreteCommandPath); err != nil || !ok || c != (ConcreteCommandPath{Endpoint: 3, Cluster: 6, Command: 2}) {
		t.Errorf("concrete: %#v, %v", got, err)
	}
	got, err = decode(ib([2]uint64{1, 6}, [2]uint64{2, 2}))
	if w, ok := got.(WildcardCommandPath); err != nil || !ok || w != (WildcardCommandPath{Cluster: 6, Command: 2}) {
		t.Errorf("wildcard: %#v, %v", got, err)
	}
	for name, b := range map[string][]byte{
		"no cluster": ib([2]uint64{0, 3}, [2]uint64{2, 2}),
		"no command": ib([2]uint64{0, 3}, [2]uint64{1, 6}),
		"neither":    ib([2]uint64{0, 3}),
	} {
		if p, err := decode(b); !errors.Is(err, ErrInvalidPath) || p != nil {
			t.Errorf("%s: %#v, %v; want ErrInvalidPath", name, p, err)
		}
	}
	// Each type encodes what it carries, and decodes back into itself.
	for _, p := range []CommandPath{ConcreteCommandPath{Endpoint: 0, Cluster: 0x28, Command: 1}, WildcardCommandPath{Cluster: 6, Command: 0}} {
		enc := tlv.NewEncoder()
		p.MarshalTLV(enc, tlv.AnonymousTag())
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		if back, err := decode(b); err != nil || back != p {
			t.Errorf("round trip of %#v: %#v, %v", p, back, err)
		}
	}
	if at := (WildcardCommandPath{Cluster: 6, Command: 2}).At(4); at != (ConcreteCommandPath{Endpoint: 4, Cluster: 6, Command: 2}) {
		t.Errorf("At: %#v", at)
	}
}
