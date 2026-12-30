// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestTimeSyncStartSettlementReachesTheEventLog: the transitions a stored
// DST list passed while the node was down are settled when the bridge
// starts the server (MatterStart), and their events reach the bridge's
// event log — the bridge gives the server its emitter while it assembles
// the topology, before it starts the servers. connectedhomeip settles them
// when LocalTime is read (GetLocalTime,
// TimeSynchronizationCluster.cpp:877-914 at 043d5633).
func TestTimeSyncStartSettlementReachesTheEventLog(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	us := func(at time.Time) uint64 { return uint64(at.UnixMicro() - 946684800*1_000_000) } //nolint:gosec // after 2000
	for _, tc := range []struct {
		name  string
		dst   []tsdef.DSTOffsetStruct
		event datatype.EventID
	}{
		{
			name:  "the last offset expired: DSTTableEmpty",
			dst:   []tsdef.DSTOffsetStruct{{Offset: 3600, ValidStarting: us(now.Add(-2 * time.Hour)), ValidUntil: spec.ValueOf(us(now.Add(-time.Hour)))}},
			event: tsdef.EventDstTableEmpty,
		},
		{
			name: "an offset expired before the next starts: DSTStatus",
			dst: []tsdef.DSTOffsetStruct{
				{Offset: 3600, ValidStarting: us(now.Add(-2 * time.Hour)), ValidUntil: spec.ValueOf(us(now.Add(-time.Hour)))},
				{Offset: 3600, ValidStarting: us(now.Add(time.Hour)), ValidUntil: spec.NullOf[uint64]()},
			},
			event: tsdef.EventDstStatus,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				st := memstore.New()
				raw, err := json.Marshal(tc.dst)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.SetSetting(context.Background(), store.Setting("timesync.dst_offset"), string(raw)); err != nil {
					t.Fatal(err)
				}
				// A real time: the node's UTC is known.
				ts, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: st, Clock: clocktest.New(now)})
				if err != nil {
					t.Fatal(err)
				}
				b := startOn(t, newTestNet(), wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, func(b *Bridge) {
					mustAttachRoot(t, b, []contract.ClusterServer{ts})
				})
				if got := b.EventLog().Query(0, tsdef.ClusterID, tc.event, 0); len(got) != 1 {
					t.Errorf("event 0x%02X logged %d times after Start, want once", tc.event, len(got))
				}
			})
		})
	}
}
