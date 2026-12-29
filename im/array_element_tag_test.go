// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2023 Project CHIP Authors, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package im

import (
	"bytes"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// tagFirstElement gives the first element of the array at context tag
// arrayTag a context tag of its own: the element's control byte gains the
// one-byte context tag form and the tag byte follows it.
func tagFirstElement(t *testing.T, wire []byte, arrayTag uint8) []byte {
	t.Helper()
	at := bytes.Index(wire, []byte{0x36, arrayTag})
	if at < 0 || at+2 >= len(wire) || wire[at+2]&0xE0 != 0 {
		t.Fatalf("no array at context tag %d with an anonymous first element in % X", arrayTag, wire)
	}
	el := at + 2
	out := append([]byte(nil), wire[:el]...)
	out = append(out, wire[el]|0x20, 0x05)
	return append(out, wire[el+1:]...)
}

// TestArrayElementWithATagIsMalformed is a standing guard: every array a
// message reader walks treats an element that carries a tag as it treats
// an element of the wrong type, since array elements are anonymous
// (UnexpectedDataError, TlvArray.ts:84-85 of matter.js at 2fc8945be;
// kTLVType_Array, src/lib/core/TLVReader.cpp:865-868 of connectedhomeip at
// 043d5633).
// Each case decodes untagged first, so the refusal is the tag's alone.
func TestArrayElementWithATagIsMalformed(t *testing.T) {
	t.Parallel()
	attrPath := []ConcreteAttributePath{{Endpoint: 1, Cluster: 6, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}}
	eventPath := []ConcreteEventPath{{Endpoint: 1, Cluster: 0x3B, Event: 1, HasEndpoint: true, HasCluster: true, HasEvent: true}}
	read := func(r ReadRequest) []byte { return encodeWith(versiontest.At(r.MarshalTLV)) }
	sub := func(r SubscribeRequest) []byte { return encodeWith(versiontest.At(r.MarshalTLV)) }
	uintWriter := func(enc *tlv.Encoder, tag tlv.Tag, _ AttributeValue) error { enc.PutUint(tag, 1); return nil }
	statusIB := StatusIB{Status: contract.StatusSuccess}
	cmdPath := ConcreteCommandPath{Endpoint: 1, Cluster: 6, Command: 1}

	type decoded struct {
		n   int // elements decoded from the array under test
		err error
	}
	cases := []struct {
		name     string
		wire     []byte
		arrayTag uint8
		decode   func([]byte) decoded
	}{
		{"ReadRequest AttributeRequests", read(ReadRequest{AttributeRequests: attrPath, FabricFiltered: true}), tagReadReqAttributeRequests, func(b []byte) decoded {
			r, err := UnmarshalReadRequestTLV(tlv.NewDecoder(b))
			return decoded{len(r.AttributeRequests), err}
		}},
		{"ReadRequest EventRequests", read(ReadRequest{EventRequests: eventPath, FabricFiltered: true}), tagReadReqEventRequests, func(b []byte) decoded {
			r, err := UnmarshalReadRequestTLV(tlv.NewDecoder(b))
			return decoded{len(r.EventRequests), err}
		}},
		{"ReadRequest EventFilters", read(ReadRequest{EventRequests: eventPath, EventFilters: []EventMinimumNumber{{EventMin: 1}}, FabricFiltered: true}), tagReadReqEventFilters, func(b []byte) decoded {
			r, err := UnmarshalReadRequestTLV(tlv.NewDecoder(b))
			return decoded{len(r.EventFilters), err}
		}},
		{"ReadRequest DataVersionFilters", read(ReadRequest{AttributeRequests: attrPath, DataVersionFilters: []DataVersionFilter{{Endpoint: 1, Cluster: 6, DataVersion: 1}}, FabricFiltered: true}), tagReadReqDataVersionFilters, func(b []byte) decoded {
			r, err := UnmarshalReadRequestTLV(tlv.NewDecoder(b))
			return decoded{len(r.DataVersionFilters), err}
		}},
		{"SubscribeRequest AttributeRequests", sub(SubscribeRequest{AttributeRequests: attrPath, MaxIntervalCeiling: 10, FabricFiltered: true}), tagSubReqAttributeRequests, func(b []byte) decoded {
			r, err := UnmarshalSubscribeRequestTLV(tlv.NewDecoder(b))
			return decoded{len(r.AttributeRequests), err}
		}},
		{"SubscribeRequest EventRequests", sub(SubscribeRequest{EventRequests: eventPath, MaxIntervalCeiling: 10, FabricFiltered: true}), tagSubReqEventRequests, func(b []byte) decoded {
			r, err := UnmarshalSubscribeRequestTLV(tlv.NewDecoder(b))
			return decoded{len(r.EventRequests), err}
		}},
		{"WriteRequest WriteRequests", encodeWith(func(enc *tlv.Encoder) {
			WriteRequest{Writes: []AttributeWrite{{Path: attrPath[0]}}}.MarshalTLV(enc, versiontest.IM(), uintWriter)
		}), tagWriteReqWriteRequests, func(b []byte) decoded {
			r, err := UnmarshalWriteRequestTLV(tlv.NewDecoder(b), nil)
			return decoded{len(r.Writes), err}
		}},
		{"InvokeRequest InvokeRequests", encodeWith(func(enc *tlv.Encoder) {
			MarshalInvokeRequestTLV(enc, versiontest.IM(), InvokeRequest{Invokes: []CommandInvocation{{Path: cmdPath}}}, func(enc *tlv.Encoder, tag tlv.Tag, _ any) {
				enc.StartStruct(tag)
				_ = enc.EndContainer()
			})
		}), tagInvokeReqInvokeRequests, func(b []byte) decoded {
			r, err := UnmarshalInvokeRequestTLV(tlv.NewDecoder(b), nil)
			return decoded{len(r.Invokes), err}
		}},
		{"WriteResponse WriteResponses", encodeWith(versiontest.At(WriteResponse{Responses: []AttributeStatus{{Path: attrPath[0], Status: statusIB}}}.MarshalTLV)), tagWriteRespResponses, func(b []byte) decoded {
			r, err := UnmarshalWriteResponseTLV(tlv.NewDecoder(b))
			return decoded{len(r.Responses), err}
		}},
		{"ReportData AttributeReports", encodeWith(func(enc *tlv.Encoder) {
			ReportData{Reports: []AttributeReport{{Path: attrPath[0], Status: statusIB, IsStatus: true}}}.MarshalTLV(enc, versiontest.IM(), uintWriter)
		}), tagReportAttributeReports, func(b []byte) decoded {
			r, err := UnmarshalReportDataTLV(tlv.NewDecoder(b), nil, nil)
			return decoded{len(r.Reports), err}
		}},
		{"ReportData EventReports", encodeWith(func(enc *tlv.Encoder) {
			ReportData{EventReports: []EventReport{{Path: eventPath[0], Status: statusIB, IsStatus: true}}}.MarshalTLV(enc, versiontest.IM(), uintWriter)
		}), tagReportEventReports, func(b []byte) decoded {
			r, err := UnmarshalReportDataTLV(tlv.NewDecoder(b), nil, nil)
			return decoded{len(r.EventReports), err}
		}},
		{"InvokeResponse InvokeResponses", encodeWith(func(enc *tlv.Encoder) {
			InvokeResponse{Responses: []InvokeResponseEntry{{Path: cmdPath, Status: statusIB, IsStatus: true}}}.MarshalTLV(enc, versiontest.IM(), nil)
		}), tagInvokeRespResponses, func(b []byte) decoded {
			r, err := UnmarshalInvokeResponseTLV(tlv.NewDecoder(b), nil)
			return decoded{len(r.Responses), err}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.decode(tc.wire); got.err != nil || got.n != 1 {
				t.Fatalf("untagged: %d element(s), err %v; want 1 and nil", got.n, got.err)
			}
			if got := tc.decode(tagFirstElement(t, tc.wire, tc.arrayTag)); got.err == nil {
				t.Fatalf("tagged: decoded %d element(s), want an error", got.n)
			}
		})
	}
}
