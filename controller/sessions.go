// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"fmt"

	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// SessionIntervals are the controller's own session intervals, reported
// to every peer in its handshakes ([Config].Sessions): the one type of
// both roles, [sessionparams.Intervals] — matter.js keeps one
// SessionIntervals for both (packages/protocol/src/session/SessionIntervals.ts:11-34),
// and node.SessionIntervals names the same type. The active threshold is
// bounded by the uint16 it is encoded as (SessionManager.ts:63-69,
// assertActiveThreshold).
type SessionIntervals = sessionparams.Intervals

// validSessions refuses intervals the session parameters cannot carry as
// [ErrConfiguration], wrapping every reason [sessionparams.Intervals.Validate]
// gives; nil is the Matter defaults.
func validSessions(s *SessionIntervals) error {
	if s == nil {
		return nil
	}
	if err := s.Validate(); err != nil {
		return fmt.Errorf("%w: Sessions: %w", ErrConfiguration, err)
	}
	return nil
}
