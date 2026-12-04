// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

// This file installs the module-internal seam that
// [thingfabric.dev/go-fabric/bridge/bridgetest] reads. It declares no
// exported identifier on purpose: the affordances an external test needs —
// serving a connection, driving one pump tick — are test support, and test support that lives on *Bridge is
// production API that every consumer sees and some consumer eventually
// depends on. See the bridgeseam package doc for why the indirection is what
// it is.

import (
	"time"

	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport"

	"thingfabric.dev/go-fabric/internal/bridgeseam"
	"thingfabric.dev/go-fabric/transport/udp"
)

func init() {
	bridgeseam.CaseResponder = func(a any) *sigma.Responder {
		ca, ok := a.(*CaseAdapter)
		if !ok || ca == nil {
			return nil
		}
		return ca.snapshotResponder()
	}

	bridgeseam.ServeConn = func(b any, c transport.Conn) (func([]byte), func(), func(), bool) {
		br, ok := b.(*Bridge)
		if !ok || br == nil || c == nil {
			return nil, nil, nil, false
		}
		r := br.newConnReceiver(c)
		return r.deliver, r.close, r.wait, true
	}

	bridgeseam.UseListener = func(b any, open func() (*udp.Listener, error)) bool {
		br, ok := b.(*Bridge)
		if !ok || br == nil || open == nil || br.cfg.TCP.Incoming || br.startClaim.Load() {
			return false
		}
		br.openUDP.Store(&open)
		return true
	}

	bridgeseam.AckPumpTick = func(b any, now time.Time) (int, bool) {
		br, ok := b.(*Bridge)
		if !ok || br == nil {
			return 0, false
		}
		br.mu.RLock()
		tracker := br.ackTracker
		outbound := br.outboundReliable
		br.mu.RUnlock()
		return br.ackPumpTick(tracker, outbound, now), true
	}

	bridgeseam.SubscriptionPersistence = func(b any) (bool, int, bool) {
		br, ok := b.(*Bridge)
		if !ok || br == nil {
			return false, 0, false
		}
		br.resumption.mu.Lock()
		defer br.resumption.mu.Unlock()
		return !br.resumption.disabled, len(br.resumption.former), true
	}
}
