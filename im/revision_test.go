// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// TestEveryMessageStatesTheRevisionItIsGiven: each of the ten messages ends
// with the InteractionModelRevision its encoder was handed, and one handed
// none has no bytes: the package puts no revision of its own in its place
// (ADR 0039).
func TestEveryMessageStatesTheRevisionItIsGiven(t *testing.T) {
	t.Parallel()
	noFields := func(enc *tlv.Encoder, tag tlv.Tag, _ any) { enc.StartStruct(tag); _ = enc.EndContainer() }
	noValue := func(*tlv.Encoder, tlv.Tag, AttributeValue) error { return nil }
	for name, marshal := range map[string]func(*tlv.Encoder, datatype.InteractionModelRevision){
		"StatusResponse":    StatusResponse{}.MarshalTLV,
		"ReadRequest":       ReadRequest{}.MarshalTLV,
		"SubscribeRequest":  SubscribeRequest{}.MarshalTLV,
		"SubscribeResponse": SubscribeResponse{}.MarshalTLV,
		"TimedRequest":      TimedRequest{}.MarshalTLV,
		"WriteResponse":     WriteResponse{}.MarshalTLV,
		"ReportData": func(enc *tlv.Encoder, rev datatype.InteractionModelRevision) {
			ReportData{}.MarshalTLV(enc, rev, noValue)
		},
		"WriteRequest": func(enc *tlv.Encoder, rev datatype.InteractionModelRevision) {
			_ = WriteRequest{}.MarshalTLV(enc, rev, noValue)
		},
		"InvokeRequest": func(enc *tlv.Encoder, rev datatype.InteractionModelRevision) {
			MarshalInvokeRequestTLV(enc, rev, InvokeRequest{}, noFields)
		},
		"InvokeResponse": func(enc *tlv.Encoder, rev datatype.InteractionModelRevision) {
			InvokeResponse{}.MarshalTLV(enc, rev, noFields)
		},
	} {
		enc := tlv.NewEncoder()
		marshal(enc, 99)
		b, err := enc.Bytes()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var last tlv.Element
		for dec := tlv.NewDecoder(b); ; {
			el, err := dec.Next()
			if err != nil {
				break
			}
			if !el.IsEndContainer {
				last = el
			}
		}
		if last.Tag.Number != 0xFF || last.Uint != 99 {
			t.Errorf("%s ends with tag %d = %d, want revision 99 under 255", name, last.Tag.Number, last.Uint)
		}

		enc = tlv.NewEncoder()
		marshal(enc, 0)
		if _, err := enc.Bytes(); !errors.Is(err, ErrNoRevision) {
			t.Errorf("%s without a revision: %v, want ErrNoRevision", name, err)
		}
	}
}
