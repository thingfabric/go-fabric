// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// TestTraceNamesEachElement: the interaction model names, for the device
// side's command report, the request element each response entry answers
// — two data elements on one attribute included — and the layer that
// ended a Write as a whole.
func TestTraceNamesEachElement(t *testing.T) {
	onOff := ConcreteAttributePath{Endpoint: 1, HasEndpoint: true, Cluster: 0x0006, HasCluster: true, Attribute: 0x4001, HasAttribute: true}
	d := &fakeDispatcher{writeStat: contract.StatusSuccess, invokeStat: contract.StatusSuccess}
	ctx, tr := pairsignal.WithTrace(unchecked(), time.Now)
	flagged := onOff
	flagged.WildcardPathFlags = 1
	req := WriteRequest{Writes: []AttributeWrite{
		{Path: onOff, Value: AttributeValue{Value: uint16(1)}},
		{Path: onOff, Value: AttributeValue{Value: uint16(2)}},
		{Path: flagged, Value: AttributeValue{Value: uint16(3)}},
	}}
	wr := HandleWrite(ctx, d, contract.SubjectOf(ctx), req).Response
	if len(wr.Responses) != 2 || wr.Status != contract.StatusInvalidAction {
		t.Fatalf("response %+v", wr)
	}
	for i := range wr.Responses {
		if idx, ok := tr.IndexOf(i); !ok || idx != i {
			t.Errorf("entry %d answers element %d %v", i, idx, ok)
		}
	}
	if o, ok := tr.End(); !ok || o != pairsignal.OriginMessage {
		t.Errorf("end origin %q %v", o, ok)
	}

	undecodable := AttributeWrite{Path: onOff, Value: AttributeValue{Value: UndecodableValue{}}}
	if g := valueGateFor(undecodable); g == nil || g.origin != pairsignal.OriginValidation {
		t.Errorf("an undecodable value's gate %+v", g)
	}

	ictx, itr := pairsignal.WithTrace(unchecked(), time.Now)
	ir := HandleInvokeRequest(ictx, d, contract.SubjectOf(ictx), InvokeRequest{Invokes: []CommandInvocation{
		{Path: ConcreteCommandPath{Endpoint: 1, Cluster: 0x0006, Command: 0}},
		{Path: ConcreteCommandPath{Endpoint: 1, Cluster: 0x0006, Command: 1}},
	}})
	if len(ir.Responses) != 2 {
		t.Fatalf("invoke response %+v", ir)
	}
	if idx, ok := itr.IndexOf(1); !ok || idx != 1 {
		t.Errorf("the second command's entry answers element %d %v", idx, ok)
	}
}
