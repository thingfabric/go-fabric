// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package ble

import (
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// ListeningMeter accumulates the time a [Central]'s radio scanned, which
// the central reports as [ListeningClock.ListeningTime] — matter.js
// BleListeningClock (packages/protocol/src/common/BleListeningClock.ts:9-37).
// A central calls Start when its radio reports that it scans and Stop when
// the radio stopped or can no longer scan. It is safe for concurrent use;
// the zero value is not usable, use [NewListeningMeter].
type ListeningMeter struct {
	clock clock.Clock

	// mu guards running, since and total.
	mu      sync.Mutex
	since   time.Time
	running bool
	total   time.Duration
}

// NewListeningMeter returns a meter on clk; nil is the system clock.
func NewListeningMeter(clk clock.Clock) *ListeningMeter {
	if clk == nil {
		clk = clock.System{}
	}
	return &ListeningMeter{clock: clk}
}

// Start records that the radio scans; while it does, another Start leaves the
// first one's time (BleListeningClock.ts:16-19).
func (m *ListeningMeter) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running {
		m.since, m.running = m.clock.Now(), true
	}
}

// Stop records that the radio stopped scanning; a Stop without a running
// scan changes nothing (BleListeningClock.ts:21-28).
func (m *ListeningMeter) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running {
		return
	}
	m.total += m.clock.Now().Sub(m.since)
	m.running = false
}

// Total is the scan time so far, a scan still running included
// (BleListeningClock.ts:30-36).
func (m *ListeningMeter) Total() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running {
		return m.total
	}
	return m.total + m.clock.Now().Sub(m.since)
}
