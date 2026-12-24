// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
)

// earlierRecord is the row of [subscribeOverCASE]'s subscription, spelled
// out: the version 1 shape a store may hold from an earlier run.
func earlierRecord(id uint32) string {
	return fmt.Sprintf(`{"v":1,"subscriptionId":%d,"peerAddress":{"fabricIndex":1,"nodeId":3233857728},"attributeRequests":[{"endpointId":0,"clusterId":31,"attributeId":0}],"isFabricFiltered":true,"minIntervalFloor":0,"maxIntervalCeiling":120000,"maxInterval":120000,"sendInterval":60000}`, id)
}

// TestSubscriptionRecordKeepsItsShape: a subscription is recorded in the
// shape [earlierRecord] spells out, for the subscriber it was made for.
func TestSubscriptionRecordKeepsItsShape(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		st, nw := newMemSubscriptionStore(), newTestNet()
		ctrl := newFakeController(t, nw, newResumeFabric(t))
		run := startResumeDevice(t, nw, st, nil)
		ctrl.setBridge(run.addr(t))
		id := subscribeOverCASE(t, run, ctrl)
		settle(t, "the subscription to be persisted", func() bool { return slices.Equal(st.ids(), []uint32{id}) })
		st.mu.Lock()
		defer st.mu.Unlock()
		if row := st.rows[id]; string(row.payload) != earlierRecord(id) || row.fabric != resumeFabricIndex || uint64(row.node) != resumeCtrlNode {
			t.Errorf("fabric %d, node %#x, %s\nwant fabric %d, node %#x, %s", row.fabric, row.node, row.payload, resumeFabricIndex, resumeCtrlNode, earlierRecord(id))
		}
	})
}

// TestAnEarlierRecordIsReestablished: a stored row of that shape is taken up
// after a restart: the subscription primes and reports its data under the old
// id, and is recorded again in the same shape.
func TestAnEarlierRecordIsReestablished(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const id = uint32(0xA1B2C3D4)
		fab, st, nw := newResumeFabric(t), newMemSubscriptionStore(), newTestNet()
		st.rows[id] = memRow{fabric: resumeFabricIndex, node: datatype.NodeID(resumeCtrlNode), payload: []byte(earlierRecord(id))}
		ctrl := newFakeController(t, nw, fab)
		run := startResumeDevice(t, nw, st, func(br *Bridge, sessions *operational.Manager) {
			br.AttachCaseInitiatorProvider(resumeInitiatorProvider(fab, sessions))
			br.AttachOperationalResolver(staticResolver{addr: ctrl.addr})
		})
		ctrl.setBridge(run.addr(t))
		if res := run.br.ReestablishFormerSubscriptions(context.Background()); !slices.Equal(res.Reestablished, []uint32{id}) {
			t.Fatalf("re-established %+v, want %#x", res, id)
		}
		if priming := ctrl.nextReport(t, time.Second); priming.subID != id || priming.attrs == 0 {
			t.Fatalf("priming report %+v, want data under %#x", priming, id)
		}
		settle(t, "the subscription to be recorded again", func() bool { return slices.Equal(st.ids(), []uint32{id}) })
		st.mu.Lock()
		again := string(st.rows[id].payload)
		st.mu.Unlock()
		if again != earlierRecord(id) {
			t.Errorf("recorded again as %s\nwant %s", again, earlierRecord(id))
		}
		run.subs.OnAttributeChanged(accessControlACLPath())
		if ongoing := ctrl.nextReport(t, 2*time.Second); ongoing.subID != id || ongoing.attrs == 0 {
			t.Errorf("ongoing report %+v, want data under %#x", ongoing, id)
		}
	})
}
