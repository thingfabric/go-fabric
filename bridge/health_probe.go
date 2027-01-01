// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/observe"
)

// HealthComponentName is the tracker component the Matter bridge
// reports under. Multi-CCU deployments share one bridge instance so
// the name is intentionally not scoped per central.
const HealthComponentName = "matter"

// DefaultProbeInterval matches the MQTT and SQLite probe cadence so an
// operator scanning the Diagnostics surface sees every probe update on
// the same rhythm. Two missed probes downgrade the component to
// UNKNOWN via the tracker's StaleAfter rule.
const DefaultProbeInterval = 30 * time.Second

// Status is the minimal contract the probe needs from the
// running bridge. The concrete [*Bridge] satisfies it; tests can drop in a
// fake.
type Status interface {
	// LocalAddr returns the bound UDP `host:port` of the operational
	// listener, or the empty string when the bridge has not started
	// (or has been torn down). Empty string is the unhealthy signal.
	LocalAddr() string
	// NetworkErr returns why controllers do not reach the bridge although it
	// is bound, nil while nothing is known to be wrong
	// ([Bridge.NetworkErr]). A non-nil error is unhealthy.
	NetworkErr() error
}

// HealthSample is everything this probe has to say about the bridge: a
// verdict and the stable, un-localized machine string that explains it.
// It is deliberately narrower than the daemon's tracker sample — the
// probe never sets a catalogue key, a timestamp or the staleness
// exemption — so the Matter subtree needs no dependency on the tracker
// package. The host converts on the way in.
type HealthSample struct {
	Healthy bool
	// Note is the stable, English machine string. The tracker's scoring
	// treats it as a sentinel, so it must stay stable and un-localized.
	Note string
}

// HealthRecorder is the slim tracker contract the probe touches. The
// daemon's health tracker satisfies it through a host-side adapter that
// translates [HealthSample] into the tracker's own sample type.
//
// ctx, a notification's, is the context the caller handed
// [StartHealthProbe], without its cancellation and deadline: a sample is
// told whole even when the probe stops meanwhile.
type HealthRecorder interface {
	Record(ctx context.Context, name string, sample HealthSample)
	// RecordUnhealthy states an unhealthy condition rather than sampling one,
	// so it takes effect without the flap-damping Record applies.
	RecordUnhealthy(ctx context.Context, name string, sample HealthSample)
}

// StartHealthProbe spawns a goroutine that polls the Matter bridge on
// a fixed cadence and reports to tracker whether it can be reached: its
// operational socket is bound and receives, and its DNS-SD advertiser
// answers. The
// returned stop function cancels the goroutine and waits for it to
// exit.
//
// Silent when status or tracker is nil — same shape as the MQTT and
// SQLite probes so callers can wire it unconditionally during boot
// even when the Matter feature flag is off.
func StartHealthProbe(
	ctx context.Context,
	status Status,
	tracker HealthRecorder,
	interval time.Duration,
) func() {
	return StartHealthProbeWithClock(ctx, clock.System{}, status, tracker, interval)
}

// StartHealthProbeWithClock is [StartHealthProbe] with the probe interval
// on c instead of the system clock; nil is [clock.System].
func StartHealthProbeWithClock(
	ctx context.Context,
	c clock.Clock,
	status Status,
	tracker HealthRecorder,
	interval time.Duration,
) func() {
	c = clock.Or(c)
	if status == nil || tracker == nil {
		return func() {}
	}
	if interval <= 0 {
		interval = DefaultProbeInterval
	}
	pctx, cancel := context.WithCancel(ctx)
	rctx := context.WithoutCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		probeOnce(rctx, status, tracker)
		ticker := c.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-pctx.Done():
				return
			case <-ticker.C():
				probeOnce(rctx, status, tracker)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// probeOnce records one sample. status and tracker are the host's: a panic of
// theirs costs the sample, and the next tick probes again.
func probeOnce(ctx context.Context, status Status, tracker HealthRecorder) {
	observe.Contain(nil, "matter.bridge.panic", "health_probe", func() { probe(ctx, status, tracker) })
}

func probe(ctx context.Context, status Status, tracker HealthRecorder) {
	addr := status.LocalAddr()
	if err := status.NetworkErr(); addr != "" && err != nil {
		tracker.RecordUnhealthy(ctx, HealthComponentName, HealthSample{
			Note: fmt.Sprintf("bridge not reachable (addr=%s): %v", addr, err),
		})
		return
	}
	if addr != "" {
		tracker.Record(ctx, HealthComponentName, HealthSample{
			Healthy: true,
			Note:    fmt.Sprintf("listening (addr=%s)", addr),
		})
		return
	}
	// Listener gone. Escalate immediately via the double-sample
	// flap-damp rule — matches the MQTT-disconnected handling.
	// A listener that is not bound is a condition, not a sample, so it is
	// reported rather than probed — this used to record twice with an
	// invented "(escalated)" note to get past the tracker's flap-damping.
	tracker.RecordUnhealthy(ctx, HealthComponentName, HealthSample{
		Note: "bridge listener not bound",
	})
}
