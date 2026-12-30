// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/operational"
)

// TestSendInterval_LongMaxIntervalStillBeatsSessionIdleTimeout pins the
// heartbeat cadence against the operational idle reaper. The bridge
// accepts MaxIntervalCeiling up to an hour, and the publisher heartbeat
// is the only traffic on an otherwise quiet CASE session — so a cadence
// derived from maxInterval alone lets the reaper evict the session (and
// with it the subscription) long before the next report is due. Two
// heartbeats must fit inside the idle TTL so a single lost report does
// not cost the session.
func TestSendInterval_LongMaxIntervalStillBeatsSessionIdleTimeout(t *testing.T) {
	t.Parallel()
	ch := make(chan reporterCall, 4)
	m := newManager(subscription.Config{Version: versiontest.Profile()}, chanReporter(ch))

	args := defaultArgs()
	args.MaxIntervalCeiling = 3600 // the manager's default negotiation ceiling
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	t0 := time.Now()
	subscriptionseam.Of(m).Tick(context.Background(), t0.Add(operational.SessionIdleTimeout/2))
	select {
	case <-ch:
	default:
		t.Fatalf("no heartbeat within half the %v session idle timeout — the reaper closes the session first",
			operational.SessionIdleTimeout)
	}
}

// TestSendInterval_FloorAboveSessionIdleTimeoutIsKept: a subscriber's
// MinIntervalFloor is its rate limit and is not shortened to fit the idle
// reaper's timeout; the reaper spares a session that carries a live
// subscription instead.
func TestSendInterval_FloorAboveSessionIdleTimeoutIsKept(t *testing.T) {
	t.Parallel()
	m := newManager(subscription.Config{Version: versiontest.Profile()}, nil)
	args := defaultArgs()
	args.MinIntervalFloor = 600
	args.MaxIntervalCeiling = 3600
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if got := sub.SendInterval(); got != 10*time.Minute || got <= operational.SessionIdleTimeout {
		t.Fatalf("SendInterval = %v, want the 10 min floor (above the %v idle timeout)", got, operational.SessionIdleTimeout)
	}
}
