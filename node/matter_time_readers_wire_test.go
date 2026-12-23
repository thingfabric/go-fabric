// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Copyright 2015-2017 Nest Labs, Inc, Apache-2.0.

package node_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
)

// switchedFaults is a fault port whose hardware list a test sets.
type switchedFaults struct {
	mu  sync.Mutex
	hw  []uint8
	cbs []func()
}

func (f *switchedFaults) MatterActiveFaults(context.Context) contract.Faults {
	f.mu.Lock()
	defer f.mu.Unlock()
	return contract.Faults{Hardware: append([]uint8(nil), f.hw...)}
}

func (f *switchedFaults) OnMatterValueChanged(fn func(context.Context)) func() {
	cb := func() { fn(context.Background()) }
	f.mu.Lock()
	f.cbs = append(f.cbs, cb)
	f.mu.Unlock()
	return func() {}
}

func (f *switchedFaults) set(hw ...uint8) {
	f.mu.Lock()
	f.hw = hw
	cbs := append([]func(){}, f.cbs...)
	f.mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
}

// TestRootReadersFollowTheNodesUTC (issue 445): after SetUTCTime moves the
// root's UTCTime an hour away from the host clock, the root's other
// readers of real time follow it — an event's EpochTimestamp (chip
// EventManagement.cpp:433-439 at 043d5633, GetClock_RealTimeMS) and
// DiagnosticLogs' UTCTimeStamp — not the host clock, as connectedhomeip's
// servers read the one system clock SetUTCTime sets
// (TimeSynchronizationCluster.cpp:858-875).
func TestRootReadersFollowTheNodesUTC(t *testing.T) {
	t.Parallel()
	faults := &switchedFaults{}
	site := fabrictest.NewSite(t, fabrictest.Options{Clock: clock.System{}})
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Configure: func(cfg *node.Config) { cfg.Faults = faults },
	}})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	set := time.Now().Add(time.Hour)
	res, err := fabrictest.Invoke(ctx, pair, 0, tsdef.SetUtcTimeRequest{UtcTime: uint64(set.UnixMicro() - 946684800_000_000), Granularity: tsdef.GranularityMillisecondsGranularity}) //nolint:gosec // after the epoch
	if err != nil || res.Status != contract.StatusSuccess {
		t.Fatalf("SetUTCTime: %+v %v", res, err)
	}
	nearSet := func(unixMS int64) bool {
		d := unixMS - set.UnixMilli()
		return d > -60_000 && d < 60_000
	}

	// The event log's stamp.
	// The server re-reads the faults on its own goroutine: read until the
	// event is there.
	faults.set(uint8(gendiagdef.HardwareFaultSensor))
	var events []client.EventData
	for range 100 {
		var err error
		events, err = fabrictest.Events(ctx, pair, im.ConcreteEventPath{Endpoint: 0, Cluster: gendiagdef.ClusterID, Event: gendiagdef.EventHardwareFaultChange, HasEndpoint: true, HasCluster: true, HasEvent: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(events) > 0 {
			break
		}
	}
	if len(events) == 0 {
		t.Fatal("no HardwareFaultChange event")
	}
	if ms := int64(events[len(events)-1].Timestamp); !nearSet(ms) { //nolint:gosec // milliseconds of this century
		t.Errorf("event EpochTimestamp %d ms, want the node's UTC near %d, not the host clock's %d", ms, set.UnixMilli(), time.Now().UnixMilli())
	}

	// DiagnosticLogs' UTCTimeStamp.
	res, err = fabrictest.Invoke(ctx, pair, 0, diaglogsdef.RetrieveLogsRequestRequest{Intent: diaglogsdef.IntentEndUserSupport, RequestedProtocol: diaglogsdef.TransferProtocolResponsePayload})
	if err != nil || res.Status != contract.StatusSuccess || !res.HasFields {
		t.Fatalf("RetrieveLogs: %+v %v", res, err)
	}
	var resp diaglogsdef.RetrieveLogsResponse
	if err := resp.DecodeTLV(res.Fields); err != nil {
		t.Fatal(err)
	}
	if resp.UtcTimeStamp == nil {
		t.Fatalf("RetrieveLogs %+v carries no UTCTimeStamp", resp)
	}
	if ms := int64(*resp.UtcTimeStamp/1000) + 946684800_000; !nearSet(ms) { //nolint:gosec // microseconds of this century
		t.Errorf("UTCTimeStamp at %d ms, want the node's UTC near %d", ms, set.UnixMilli())
	}
}
