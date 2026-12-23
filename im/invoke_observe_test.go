// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/thobserve"
)

// TestHandleInvokeRequestObserved: a harness's sink sees every answer with the
// command it answers — a response, a status, and a command whose fields were
// refused before any server ran — and what is answered is the same as without
// one.
func TestHandleInvokeRequestObserved(t *testing.T) {
	t.Parallel()
	type fields struct{ N int }
	batch := InvokeRequest{Invokes: []CommandInvocation{
		{Path: ConcreteCommandPath{Endpoint: 1, Cluster: 0x0006, Command: 1}, Fields: fields{1}, CommandRef: 1, HasCommandRef: true},
		{Path: ConcreteCommandPath{Endpoint: 1, Cluster: 0x0006, Command: 2}, DecodeStatus: contract.StatusConstraintError, CommandRef: 2, HasCommandRef: true},
	}}
	d := &fakeDispatcher{invokeRes: fields{7}, invokeStat: contract.StatusSuccess}
	var seen []thobserve.Invoke
	ctx := thobserve.With(unchecked(), func(in thobserve.Invoke) { seen = append(seen, in) })
	with := HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), batch)
	without := HandleInvokeRequest(unchecked(), d, contract.SubjectOf(unchecked()), batch)
	if len(with.Responses) != 2 || len(without.Responses) != 2 {
		t.Fatalf("%d and %d responses, want 2", len(with.Responses), len(without.Responses))
	}
	for i := range with.Responses {
		if with.Responses[i] != without.Responses[i] {
			t.Errorf("response %d is %+v with a sink, %+v without", i, with.Responses[i], without.Responses[i])
		}
	}
	if len(seen) != 2 {
		t.Fatalf("the sink saw %+v, want both commands", seen)
	}
	if a := seen[0]; a.Endpoint != 1 || a.Cluster != 0x0006 || a.Command != 1 || a.Request != (fields{1}) || a.Response != (fields{7}) || a.Status != contract.StatusSuccess {
		t.Errorf("the first command is seen as %+v", a)
	}
	if b := seen[1]; b.Command != 2 || b.Request != nil || b.Response != nil || b.Status != contract.StatusConstraintError {
		t.Errorf("the refused command is seen as %+v", b)
	}

	// Alone, without a reference, and answered with nothing.
	seen = nil
	d.invokeRes = nil
	HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), InvokeRequest{Invokes: []CommandInvocation{{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0}}}})
	d.invokeRes = NoResponse{}
	HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), InvokeRequest{Invokes: []CommandInvocation{{Path: ConcreteCommandPath{Cluster: 0x0006, Command: 0}}}})
	if len(seen) != 1 || seen[0].Status != contract.StatusSuccess {
		t.Errorf("a status alone and no answer at all are seen as %+v, want the first", seen)
	}
}
