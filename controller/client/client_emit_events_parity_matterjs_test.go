// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client_test

import (
	"context"
	"testing"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/im"
)

// TestHostReadDoesNotEmitEvents (W4-ctlim-01): a host's Node.Read with an
// event path returns the events in its Report, but neither calls
// OnEvent nor raises the persisted event cursor — only the default
// subscription while current and the newly-commissioned read emit.
// Mirrors matter.js ClientStructure.ts:426 (emitEvents defaults to false),
// :1833-1849 (#emitOccurrence), ClientNodeInteraction.ts:97-98 (a read
// passes the request's own emitEvents) and NetworkClient.ts:171-173,
// :304-308 (the two interactions that set it).
func TestHostReadDoesNotEmitEvents(t *testing.T) {
	t.Parallel()
	sr := newScriptedRegistry(t, seedCommissioned(3), nil)
	n := sr.reg.Get("peer1")
	if err := n.Start(context.Background()); err != nil { // no autoSubscribe
		t.Fatal(err)
	}
	type result struct {
		rep *client.Report
		err error
	}
	read := make(chan result, 1)
	go func() {
		rep, err := n.Read(context.Background(), client.ReadRequest{Events: []im.ConcreteEventPath{{}}})
		read <- result{rep, err}
	}()
	m := sr.next(t)
	sr.reply(t, m, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 0, nil,
		eventReport(uint64(basicinfo.EventStartUp), 500)))
	r := <-read
	if r.err != nil {
		t.Fatal(r.err)
	}
	if len(r.rep.Events) != 1 || r.rep.Events[0].Number != 500 {
		t.Fatalf("report events %+v, want event 500", r.rep.Events)
	}
	client.WaitRegistry(sr.reg)
	sr.hooks.mu.Lock()
	hooked := len(sr.hooks.events)
	sr.hooks.mu.Unlock()
	if hooked != 0 {
		t.Errorf("OnEvent called %d times for a host read", hooked)
	}
	if got := client.MaxEventNumber(n); got != 0 {
		t.Errorf("event cursor %d after a host read, want 0", got)
	}
	if h := n.EventHistory(0, 0); len(h) != 0 {
		t.Errorf("event history %+v after a host read, want none", h)
	}
}
