// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/tlv"
)

// receivedFields is a response's fields as they arrive from the device.
func receivedFields(t *testing.T, put func(*tlv.Encoder)) spec.Node {
	t.Helper()
	n, err := spec.ReadElement(tlv.NewDecoder(encodeTLV(func(e *tlv.Encoder) {
		e.StartStruct(tlv.AnonymousTag())
		put(e)
		_ = e.EndContainer()
	})))
	if err != nil {
		t.Fatal(err)
	}
	return spec.Received(n, spec.InResponse)
}

// TestFlowHoldsTheBoundsItReliesOn: the length of a certificate and the fabric
// index of a NocResponse are checked by the flow, as the decoder no longer
// refuses them in a response. The debug text, which it only prints, is not.
func TestFlowHoldsTheBoundsItReliesOn(t *testing.T) {
	t.Parallel()
	for length, ok := range map[int]bool{0: true, 600: true, 601: false} {
		cert, err := decodeCertificateChainResponse(receivedFields(t, func(e *tlv.Encoder) { e.PutOctets(tlv.ContextTag(0), make([]byte, length)) }))
		if (err == nil) != ok || ok && len(cert) != length || !ok && cert != nil {
			t.Errorf("a certificate of %d bytes: %d bytes, %v", length, len(cert), err)
		}
	}
	for index, ok := range map[uint64]bool{0: false, 1: true, 254: true, 255: false} {
		r, err := decodeNOCResponse(receivedFields(t, func(e *tlv.Encoder) {
			e.PutUint(tlv.ContextTag(0), 0)
			e.PutUint(tlv.ContextTag(1), index)
		}))
		if (err == nil) != ok || !ok && r.fabricIndex != nil {
			t.Errorf("fabric index %d: %+v, %v", index, r, err)
		}
	}
	r, err := decodeNOCResponse(receivedFields(t, func(e *tlv.Encoder) {
		e.PutUint(tlv.ContextTag(0), 5)
		e.PutUTF8(tlv.ContextTag(2), string(make([]byte, 129)))
	}))
	if err != nil || r.fabricIndex != nil || r.debugText == nil || len(*r.debugText) != 129 {
		t.Errorf("a long debug text: %+v, %v", r, err)
	}
}
