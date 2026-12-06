// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package softwareupdate

import (
	"fmt"
	"time"
)

// defaultCheckInterval is the period of the update check under the zero
// [CheckPolicy] — State.updateCheckInterval's default
// (SoftwareUpdateManager.ts:2146-2147 at db91886c, Hours(24)).
const defaultCheckInterval = 24 * time.Hour

// CheckPolicy says when the manager checks for updates on its own. The
// zero value checks every 24 hours, as matter.js does
// (State.updateCheckInterval, SoftwareUpdateManager.ts:2146-2147 at
// db91886c); [CheckEvery] sets another period and [CheckOnRequestOnly]
// turns the periodic check off. A CheckPolicy is built by those two
// functions only.
type CheckPolicy struct {
	// every is the period; 0 under the zero value is the default, and is
	// not otherwise reachable.
	every time.Duration
	// onRequest turns the periodic check off.
	onRequest bool
	// invalid holds CheckEvery's rejected period, which [New] reports.
	invalid *time.Duration
}

// CheckEvery checks for updates every d, the first check 5 to 10 minutes
// after [Manager.Start] (#nodeOnline and #initializeUpdateCheck,
// SoftwareUpdateManager.ts:284-293, :359-372 at db91886c). d must be
// positive: [New] refuses a policy built from another value.
func CheckEvery(d time.Duration) CheckPolicy {
	if d <= 0 {
		return CheckPolicy{invalid: &d}
	}
	return CheckPolicy{every: d}
}

// CheckOnRequestOnly turns the periodic update check off: [Manager.Start]
// schedules no check, the first included, and the manager checks only when
// the host calls [Manager.CheckForUpdates] or [Manager.QueryUpdates].
// Announcements, the queue, the provider, [Manager.ForceUpdate] and the
// consents work as under a period. What only the full check does then
// happens only on such a call: the stored images no node needs are purged
// by CheckForUpdates alone, and the state of a node that left the registry
// without [Manager.NodeDeleted] is dropped by a check of every node.
// matter.js always checks periodically; matterjs-server's
// checkOnRequestOnly skips even an explicit check
// (BD-Matter-OTAManager-CheckOnRequestOnly).
func CheckOnRequestOnly() CheckPolicy { return CheckPolicy{onRequest: true} }

// validate is New's check of the policy.
func (p CheckPolicy) validate() error {
	if p.invalid != nil {
		return fmt.Errorf("softwareupdate: CheckEvery needs a positive period, got %v", *p.invalid)
	}
	return nil
}

// interval is the period of the periodic check; ok is false under
// CheckOnRequestOnly.
func (p CheckPolicy) interval() (time.Duration, bool) {
	if p.onRequest {
		return 0, false
	}
	if p.every == 0 {
		return defaultCheckInterval, true
	}
	return p.every, true
}

// String describes the policy for a log line.
func (p CheckPolicy) String() string {
	if d, ok := p.interval(); ok {
		return "every " + d.String()
	}
	return "on request only"
}
