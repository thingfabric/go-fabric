// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"log/slog"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/mdns"
)

// triggerSessionReannounce resumes mDNS broadcast for fabricIndex after
// a session teardown left a peer of that fabric with zero live sessions,
// so the controller rediscovers the bridge and re-establishes CASE
// instead of showing it unresponsive. Mirrors matter.js
// packages/protocol/src/protocol/DeviceAdvertiser.ts:138-157 at 2fc8945be
// (sessions.deleted → advertisementForFabric(fabric).serviceDisconnected(),
// Advertiser.ts:69-75, which starts the "reconnect" broadcast event,
// MdnsAdvertisement.ts:134-136; a running schedule is not reset,
// Advertisement.ts:78-91): the advertiser's ServiceDisconnected
// (mdns.Responder) runs the broadcast schedule again for that fabric's
// operational service only; mdns.Noop's is empty, and a fabric without an
// announced operational service is skipped. Index 0 — a PASE session, no
// fabric — reaches no operational service and returns: a closed PASE
// session's commissioning re-advertisement is
// [Bridge.triggerCommissioningReannounce]'s (DeviceAdvertiser.ts:159-168),
// fired by the session registry's PASE close hook for the session that
// was PASE, adopted onto a fabric or not. A terminated subscription takes
// this path for its fabric (DeviceAdvertiser.ts:181-186; see
// [Bridge.AttachSubscriptionManager]).
//
// The event runs on its own goroutine, because the trigger fires from
// the reaper / receive paths which must not block on the advertiser — a
// host's advertiser included. The bridge owns
// it: Stop waits for it before the advertiser closes. No-op once the bridge
// stopped — matter.js shuts the advertiser down before removing
// sessions to prevent exactly this re-announce
// (ServerNetworkRuntime.ts:450-453 at 2fc8945be).
func (b *Bridge) triggerSessionReannounce(fabricIndex datatype.FabricIndex) {
	if fabricIndex == 0 {
		return
	}
	instance, scoped := b.operationalInstanceFor(fabricIndex)
	b.mu.RLock()
	started := b.started
	advertiser := b.advertiser
	run := started && advertiser != nil && scoped
	if run {
		// Added under mu while started: Stop's Wait follows its
		// started=false under the write lock, so no Add races it.
		b.reannounces.Add(1)
	}
	b.mu.RUnlock()
	if !run {
		return
	}
	go func() {
		defer b.reannounces.Done()
		b.contain("session_reannounce", func() {
			advertiser.ServiceDisconnected(instance, mdns.ServiceTypeOperational)
			b.logger.Debug("matter.mdns.session_reannounce.done")
		})
	}()
	// An mDNS advertisement change is exactly what an operator needs in
	// the trace when a controller stopped finding the bridge: the
	// re-announce says the records went back on the wire, and its
	// absence says they did not.
	b.diagRing().Record(b.runValues(), diagevent.Event{
		Kind:     diagevent.KindDiscovery,
		Severity: diagevent.SeverityInfo,
		Message:  "The bridge re-announced itself on the network after a controller's last session or a subscription ended.",
	})
}

// triggerCommissioningReannounce starts a new announcement round of the
// commissionable record after a PASE session closed, while the record is
// published: the commissioner that comes next — after a fail-safe expiry,
// a revoked window, a commissioner that gave up — finds a fresh round
// instead of a record announced once at the window's open. Mirrors
// matter.js packages/protocol/src/protocol/DeviceAdvertiser.ts:159-168 at
// 2fc8945be (sessions.deleted → session.isPase →
// #startCommissioningAdvertisement, which returns without a commissioning
// service — after exitCommissioningMode — or while closing) and
// FailsafeCommissioningTest.ts:106-196, :198-303: exactly one round in the
// AddNOC case, whether the session was PASE alone or adopted onto the
// fabric by AddNOC — the CASE session's close takes
// triggerSessionReannounce's operational path and announces nothing
// commissionable. Publishing the record again restarts the responder's
// startup round (mdns.Responder.Publish, same fingerprint). Runs on its
// own goroutine, bounded and awaited as triggerSessionReannounce's; a
// no-op once the bridge stopped or the record is withdrawn.
func (b *Bridge) triggerCommissioningReannounce(datatype.SessionID) {
	b.mu.RLock()
	started := b.started
	advertiser := b.advertiser
	svc, instance := b.commissioningService, b.commissioningInstanceName
	timeout := b.cfg.AdvertiseTimeout
	base := b.serve.handler
	run := started && advertiser != nil && instance != ""
	if run {
		b.reannounces.Add(1)
	}
	b.mu.RUnlock()
	if !run {
		return
	}
	if base == nil {
		base = context.Background()
	}
	go func() {
		defer b.reannounces.Done()
		ctx, cancel := clock.WithTimeout(base, b.clk(), timeout)
		defer cancel()
		err := errors.New("bridge: the advertiser panicked")
		b.contain("commissioning_reannounce", func() { err = advertiser.Publish(ctx, svc, mdns.EventStartup) })
		if err != nil {
			b.logger.DebugContext(ctx, "matter.mdns.commissioning_reannounce",
				slog.String("instance", instance), slog.Any("err", err))
			return
		}
		b.logger.InfoContext(ctx, "matter.mdns.commissioning_reannounced", slog.String("instance", instance))
	}()
}
