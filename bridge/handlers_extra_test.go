// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"io"
	"testing"

	"thingfabric.dev/go-fabric/secure/spake2"
)

// TestPaseResponderRandomIsRand: a pairing's ResponderRandom comes from
// crypto/rand, new for every pairing, and a source that fails refuses
// the request.
func TestPaseResponderRandomIsRand(t *testing.T) {
	t.Parallel()
	respond := func(source io.Reader) ([]byte, error) {
		a := NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), Iterations: 1000, Salt: []byte("SPAKE2P Key Salt"), SessionID: 1})
		if source != nil {
			a.rand = source
		}
		_, raw, err := replyParts(a.ProcessPBKDFParamRequest(freshPBKDFParamRequest(t)))
		if err != nil {
			return nil, err
		}
		resp, err := spake2.DecodePBKDFParamResponse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return resp.ResponderRandom, nil
	}
	if got, err := respond(fixedRandom{0x11}); err != nil || got[0] != 0x11 {
		t.Errorf("ResponderRandom %x, %v; want the source's", got, err)
	}
	first, err := respond(nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := respond(nil)
	if err != nil || bytes.Equal(first, second) {
		t.Errorf("two pairings without a source: %x, %x, %v; want two values", first, second, err)
	}
	if got, err := respond(bytes.NewReader(make([]byte, spake2.PBKDFRandomSize-1))); err == nil {
		t.Errorf("a source that ends early yields %x", got)
	}
}
