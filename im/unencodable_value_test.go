// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package im

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// refusedValue is a value the test writer refuses after it has begun to
// write it: the rollback must remove the struct it opened.
type refusedValue struct{}

// refusingWriter writes a uint8 and refuses a [refusedValue] midway.
func refusingWriter(enc *tlv.Encoder, tag tlv.Tag, v AttributeValue) error {
	if _, bad := v.Value.(refusedValue); bad {
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(0), 1)
		return fmt.Errorf("%w: %T", ErrUnencodableValue, v.Value)
	}
	enc.PutUint(tag, uint64(v.Value.(uint8)))
	return nil
}

// TestUnencodableValueAnswersFailure (E6): on the direct encoding path
// (ReportData.MarshalTLV, no chunker in front), an attribute value the
// writer refuses answers its path's AttributeStatusIB FAILURE and an event
// payload it refuses its EventStatusIB FAILURE; what the writer had
// written is gone, so the message decodes and the neighbours keep their
// data.
func TestUnencodableValueAnswersFailure(t *testing.T) {
	t.Parallel()
	attr := func(id datatype.AttributeID, v any) AttributeReport {
		return AttributeReport{Path: ConcreteAttributePath{Endpoint: 1, Cluster: 6, Attribute: id, HasEndpoint: true, HasCluster: true, HasAttribute: true}, Value: AttributeValue{Value: v}}
	}
	event := func(id datatype.EventID, v any) EventReport {
		return EventReport{Path: ConcreteEventPath{Endpoint: 1, Cluster: 0x3B, Event: id, HasEndpoint: true, HasCluster: true, HasEvent: true}, Number: 7, Data: AttributeValue{Value: v}}
	}
	rd := ReportData{
		Reports:      []AttributeReport{attr(0, refusedValue{}), attr(1, uint8(5))},
		EventReports: []EventReport{event(1, refusedValue{}), event(2, uint8(3))},
	}
	enc := tlv.NewEncoder()
	rd.MarshalTLV(enc, refusingWriter)
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnmarshalReportDataTLV(tlv.NewDecoder(b), nil, nil)
	if err != nil {
		t.Fatalf("decode: %v (%X)", err, b)
	}
	if len(got.Reports) != 2 || len(got.EventReports) != 2 {
		t.Fatalf("reports %+v events %+v", got.Reports, got.EventReports)
	}
	if r := got.Reports[0]; !r.IsStatus || r.Status.Status != StatusFailure || r.Path.Attribute != 0 {
		t.Errorf("refused attribute: %+v, want FAILURE", r)
	}
	if r := got.Reports[1]; r.IsStatus || r.Path.Attribute != 1 {
		t.Errorf("neighbour attribute: %+v, want its data", r)
	}
	if e := got.EventReports[0]; !e.IsStatus || e.Status.Status != StatusFailure || e.Path.Event != 1 {
		t.Errorf("refused event: %+v, want FAILURE", e)
	}
	if e := got.EventReports[1]; e.IsStatus || e.Path.Event != 2 {
		t.Errorf("neighbour event: %+v, want its data", e)
	}
}

// TestUnencodableValueFailsTheWriteRequest (E6): a client's WriteRequest
// with a value the writer refuses is an error naming the path and
// wrapping ErrUnencodableValue — the caller has no request to send, and no
// AttributeDataIB goes out with a value in place of the one asked for.
func TestUnencodableValueFailsTheWriteRequest(t *testing.T) {
	t.Parallel()
	w := WriteRequest{Writes: []AttributeWrite{
		{Path: ConcreteAttributePath{Endpoint: 1, Cluster: 6, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}, Value: AttributeValue{Value: uint8(1)}},
		{Path: ConcreteAttributePath{Endpoint: 1, Cluster: 6, Attribute: 0x4003, HasEndpoint: true, HasCluster: true, HasAttribute: true}, Value: AttributeValue{Value: refusedValue{}}},
	}}
	err := w.MarshalTLV(tlv.NewEncoder(), refusingWriter)
	if !errors.Is(err, ErrUnencodableValue) {
		t.Fatalf("MarshalTLV = %v, want ErrUnencodableValue", err)
	}
	if want := "1/0x0006/0x4003"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name the path %s", err, want)
	}
	w.Writes = w.Writes[:1]
	if err := w.MarshalTLV(tlv.NewEncoder(), refusingWriter); err != nil {
		t.Fatalf("a request of encodable values: %v", err)
	}
}
