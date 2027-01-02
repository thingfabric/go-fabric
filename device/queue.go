// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/serialqueue"
)

// queue is a device's serial goroutine (serialqueue.Queue): the `…Async`
// callbacks run on it, one after the other, in the order the changes were
// reported. The device owns it (ADR 0026 principle 5): the node starts it
// when it adds the device and stops it when it removes the device or stops,
// and waits until every queued callback ran or its caller's context ends. A
// callback handed to a queue that is not running is dropped. A callback must
// not remove its own device or stop its node without a deadline: that waits
// for the callback that called it.
type queue = serialqueue.Queue

// A callback counts as work of the node's in-flight group from its queuing
// until it returned (internal/inflight DeviceCallbacks): a fabrictest site
// does not move its clock while the host's code for a change still runs.
// Its warnings (a dropped callback, the end of an overflow) go to the
// device's logger.
func newQueue(clk *deviceClock, log *slog.Logger) *queue {
	q := serialqueue.New()
	q.SetLogger(log)
	q.CountIn(clk.InflightGroup)
	return q
}

// deviceClock is the time source of the servers a device builds: the
// node's once the device is added, [clock.System] before. A timer keeps
// the clock it was armed on.
type deviceClock struct {
	// mu guards node.
	mu   sync.Mutex
	node clock.Clock
}

func (c *deviceClock) get() clock.Clock {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.node != nil {
		return c.node
	}
	return clock.System{}
}

func (c *deviceClock) setNode(n clock.Clock) {
	c.mu.Lock()
	c.node = n
	c.mu.Unlock()
}

// Now implements [clock.Clock].
func (c *deviceClock) Now() time.Time { return c.get().Now() }

// Monotonic implements [clock.Clock].
func (c *deviceClock) Monotonic() time.Duration { return c.get().Monotonic() }

// InflightGroup is the in-flight group the node's clock carries
// (internal/inflight.Of), nil before the device is added or on a clock
// that carries none.
func (c *deviceClock) InflightGroup() *inflight.Group { return inflight.Of(c.get()) }

// AfterFunc implements [clock.Clock].
func (c *deviceClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	return c.get().AfterFunc(d, f)
}

// NewTimer implements [clock.Clock].
func (c *deviceClock) NewTimer(d time.Duration) clock.Timer { return c.get().NewTimer(d) }

// NewTicker implements [clock.Clock].
func (c *deviceClock) NewTicker(d time.Duration) clock.Ticker { return c.get().NewTicker(d) }
