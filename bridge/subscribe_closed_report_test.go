// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestReportOfAClosedSubscriptionLeavesNoRecords pins the end of a report
// that lost the race with its subscription's close: the reporter took the
// target before the close and records the report's exchange, its last
// message, a delivery or a failure after it. The state ended with the
// subscription and takes none of it.
func TestReportOfAClosedSubscriptionLeavesNoRecords(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const session, exchange = datatype.SessionID(94), datatype.ExchangeID(5)
		b := newStartedBridge(t)
		b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		sub := b.plantTarget(1, subTarget{src: loopbackSrc(), sessionID: session})
		st := reportStateOf(sub)
		if _, ok := st.current(); !ok {
			t.Fatal("the subscription has no target before its close")
		}
		if err := b.subscriptionManagerLocked().Close(sub.ID); err != nil {
			t.Fatal(err)
		}
		b.recordOngoingReport(st, sub, session, exchange, []datatype.MessageCounter{7}, &owedReport{})
		b.noteUpdateDelivered(sub, nil, time.Time{})
		b.noteSubscriptionSendError(sub, "report", errChunkUnanswered)
		if kept := reportStateKept(b, sub); len(kept) != 0 {
			t.Errorf("a closed subscription's report left %v", kept)
		}
		if _, ok := st.current(); ok {
			t.Error("a closed subscription still has a target")
		}
	})
}
