// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/tlv"
)

// commandDataIB writes a CommandDataIB under tag whose CommandFields — a
// structure holding 7 under context tag 0 — precede its CommandPath when
// fieldsFirst is set.
func commandDataIB(enc *tlv.Encoder, tag tlv.Tag, fieldsFirst bool) {
	enc.StartStruct(tag)
	fields := func() {
		enc.StartStruct(tlv.ContextTag(tagCmdDataFields))
		enc.PutUint(tlv.ContextTag(0), 7)
		_ = enc.EndContainer()
	}
	if fieldsFirst {
		fields()
	}
	enc.StartList(tlv.ContextTag(tagCmdDataPath))
	enc.PutUint(tlv.ContextTag(tagCmdPathEndpoint), 1)
	enc.PutUint(tlv.ContextTag(tagCmdPathCluster), 6)
	enc.PutUint(tlv.ContextTag(tagCmdPathCommand), 2)
	_ = enc.EndContainer()
	if !fieldsFirst {
		fields()
	}
	_ = enc.EndContainer()
}

// fieldsReaderSeeing returns a CommandFieldsReader that records the path
// it was handed in seen and returns the structure's one value.
func fieldsReaderSeeing(seen *ConcreteCommandPath) CommandFieldsReader {
	return func(path CommandPath, dec *tlv.Decoder, _ tlv.Element) (any, error) {
		*seen = path.(ConcreteCommandPath)
		var v uint64
		for {
			el, err := dec.Next()
			if err != nil {
				return nil, err
			}
			if el.IsEndContainer {
				return v, nil
			}
			v = el.Uint
		}
	}
}

// TestCommandFieldsAreDecodedWithTheFinalPath: a CommandDataIB whose
// CommandFields precede its CommandPath hands the fields reader the final
// path — on a server's InvokeRequest and in a client's InvokeResponse — as
// one in wire order does. matter.js takes the members by id and keeps
// CommandFields as raw TLV
// (packages/types/src/protocol/types/TlvCommandData.ts:18 at effbe2151).
func TestCommandFieldsAreDecodedWithTheFinalPath(t *testing.T) {
	t.Parallel()
	want := ConcreteCommandPath{Endpoint: 1, Cluster: 6, Command: 2}
	for _, fieldsFirst := range []bool{false, true} {
		var seen ConcreteCommandPath
		enc := tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutBool(tlv.ContextTag(tagInvokeReqSuppressResponse), false)
		enc.PutBool(tlv.ContextTag(tagInvokeReqTimedRequest), false)
		enc.StartArray(tlv.ContextTag(tagInvokeReqInvokeRequests))
		commandDataIB(enc, tlv.AnonymousTag(), fieldsFirst)
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		wire, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		req, err := UnmarshalInvokeRequestTLV(tlv.NewDecoder(wire), fieldsReaderSeeing(&seen))
		if err != nil {
			t.Fatalf("request, fieldsFirst=%v: %v", fieldsFirst, err)
		}
		if len(req.Invokes) != 1 {
			t.Fatalf("request, fieldsFirst=%v: %d invokes, want 1", fieldsFirst, len(req.Invokes))
		}
		got := req.Invokes[0]
		if seen.Endpoint != want.Endpoint || seen.Cluster != want.Cluster || seen.Command != want.Command ||
			got.Path != CommandPath(want) || got.Fields != uint64(7) {
			t.Errorf("request, fieldsFirst=%v: reader saw %+v, invoke %+v", fieldsFirst, seen, got)
		}

		seen = ConcreteCommandPath{}
		enc = tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutBool(tlv.ContextTag(tagInvokeRespSuppressResponse), false)
		enc.StartArray(tlv.ContextTag(tagInvokeRespResponses))
		enc.StartStruct(tlv.AnonymousTag())
		commandDataIB(enc, tlv.ContextTag(tagInvokeRespCommandData), fieldsFirst)
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		wire, err = enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		resp, err := UnmarshalInvokeResponseTLV(tlv.NewDecoder(wire), fieldsReaderSeeing(&seen))
		if err != nil {
			t.Fatalf("response, fieldsFirst=%v: %v", fieldsFirst, err)
		}
		if len(resp.Responses) != 1 {
			t.Fatalf("response, fieldsFirst=%v: %d entries, want 1", fieldsFirst, len(resp.Responses))
		}
		ent := resp.Responses[0]
		if seen.Endpoint != want.Endpoint || seen.Cluster != want.Cluster || seen.Command != want.Command ||
			ent.Response != uint64(7) {
			t.Errorf("response, fieldsFirst=%v: reader saw %+v, entry %+v", fieldsFirst, seen, ent)
		}
	}
}

// TestEventDataIsDecodedWithTheFinalPath: an EventDataIB whose Data
// precedes its Path hands the event reader the final path, as one in
// wire order does. matter.js keeps the Data as raw TLV
// (packages/types/src/protocol/types/TlvEventData.ts:26 at effbe2151).
func TestEventDataIsDecodedWithTheFinalPath(t *testing.T) {
	t.Parallel()
	for _, dataFirst := range []bool{false, true} {
		var seen ConcreteEventPath
		reader := func(path ConcreteEventPath, el tlv.Element, _ *tlv.Decoder) (AttributeValue, error) {
			seen = path
			return AttributeValue{Value: el.Uint}, nil
		}
		enc := tlv.NewEncoder()
		enc.StartArray(tlv.AnonymousTag())
		enc.StartStruct(tlv.AnonymousTag())
		enc.StartStruct(tlv.ContextTag(tagEventReportData))
		data := func() { enc.PutUint(tlv.ContextTag(tagEventDataData), 7) }
		if dataFirst {
			data()
		}
		enc.StartList(tlv.ContextTag(tagEventDataPath))
		enc.PutUint(tlv.ContextTag(tagEventPathEndpoint), 1)
		enc.PutUint(tlv.ContextTag(tagEventPathCluster), 0x28)
		enc.PutUint(tlv.ContextTag(tagEventPathEvent), 0)
		_ = enc.EndContainer()
		enc.PutUint(tlv.ContextTag(tagEventDataNumber), 1)
		enc.PutUint(tlv.ContextTag(tagEventDataPriority), 2)
		enc.PutUint(tlv.ContextTag(tagEventDataEpochTimestamp), 1000)
		if !dataFirst {
			data()
		}
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		wire, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		dec := tlv.NewDecoder(wire)
		_, _ = dec.Next() // the array opener
		reps, err := readEventReports(dec, reader)
		if err != nil {
			t.Fatalf("dataFirst=%v: %v", dataFirst, err)
		}
		if len(reps) != 1 {
			t.Fatalf("dataFirst=%v: %d reports, want 1", dataFirst, len(reps))
		}
		if seen.Endpoint != 1 || seen.Cluster != 0x28 || seen.Event != 0 || reps[0].Data.Value != uint64(7) {
			t.Errorf("dataFirst=%v: reader saw %+v, data %+v", dataFirst, seen, reps[0].Data)
		}
	}
}
