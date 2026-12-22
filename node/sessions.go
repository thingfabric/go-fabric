// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"fmt"

	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// SessionIntervals are the MRP intervals the node reports in the PASE and
// CASE session parameters and advertises in its operational DNS-SD record
// (SII, SAI, SAT): how long a peer waits before it retransmits to this
// node. A zero field is the Matter default; a nil [Config.Sessions] is the
// defaults. Mirrors matter.js SessionsBehavior.State.intervals
// (SessionsBehavior.ts:117-122 at effbe2151), which
// ServerNetworkRuntime.ts:364-367 hands the SessionManager's
// sessionParameters and DeviceAdvertiser.ts:361-364 the operational
// advertisement. The type is matter.js's one SessionIntervals for both
// roles, [sessionparams.Intervals]; its Validate is the check [New] runs.
type SessionIntervals = sessionparams.Intervals

// resolvedSessions is s with each zero field at its default; a nil s is
// the defaults ([sessionparams.Intervals.Resolved]).
func resolvedSessions(s *SessionIntervals) SessionIntervals {
	if s == nil {
		return SessionIntervals{}.Resolved()
	}
	return s.Resolved()
}

// sessionsErrors is the refusal of s [Config.validate] collects: nil for a
// nil s and for intervals the session parameters carry.
func sessionsErrors(s *SessionIntervals) []error {
	if s == nil {
		return nil
	}
	if err := s.Validate(); err != nil {
		return []error{fmt.Errorf("node: Sessions: %w", err)}
	}
	return nil
}

// SessionParameters are the session parameters the node reports to every
// PASE and CASE peer (PBKDFParamResponse tag 5, Sigma2's
// responderSessionParams): the intervals of [Config.Sessions], the node's
// MaxPathsPerInvoke and its TCP roles. Mirrors matter.js
// SessionManager.sessionParameters (SessionManager.ts:437-446 at
// effbe2151; review II, R2-P6-doc-2906).
func (n *Node) SessionParameters() SessionParameters {
	return *n.sec.responderParams
}
