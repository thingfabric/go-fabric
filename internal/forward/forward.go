// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package forward has the switches of behaviour that is written before the
// specification revision it belongs to is out. Only this module's tests turn
// one on, by [Enable]. A release acts as if the code were not there, and with
// the revision the switch goes. Mirrors matter.js Specification.ForwardFeature
// and isForwardFeatureEnabled
// (packages/model/src/common/Specification.ts:77-106), where the MatterHooks
// harness hook enables a feature.
package forward

import "sync"

// Feature names a forward feature (Specification.ForwardFeature,
// packages/model/src/common/Specification.ts:95).
type Feature string

// The forward features this module guards. matter.js names two more:
// "delay-report-data" is acted on always (BD-Matter-DelayReportData), and
// "thermostat-events" is gated here through the Ahead-of-matter.js
// register instead (cluster/thermo/ahead.go). "thermostat-msch" is no
// forward feature since matter.js released MatterScheduleConfiguration
// (#5044); its register row BD-chip-Thermostat-Schedules closed with the
// lift to db91886c, and the ID is no extension any more.
const (
	// PQCPhase1 admits the two ML-DSA keys, 44 and 65, in attestation
	// certificates (controller/attestation).
	PQCPhase1 Feature = "pqc-phase-1"
)

var (
	mu      sync.Mutex
	enabled = map[Feature]int{}
)

// Enabled reports whether f is on.
func Enabled(f Feature) bool {
	mu.Lock()
	defer mu.Unlock()
	return enabled[f] > 0
}

// Enable switches f on until the returned function is called — the test
// harness hook (MockForwardFeatures.enable). The switch is process-wide:
// a test that enables a feature runs apart from the tests that need it
// off (not in parallel with them).
func Enable(f Feature) (restore func()) {
	mu.Lock()
	enabled[f]++
	mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			enabled[f]--
			mu.Unlock()
		})
	}
}
