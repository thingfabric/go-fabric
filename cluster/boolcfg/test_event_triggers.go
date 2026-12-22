// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/contract"
)

// The BooleanStateConfiguration test event triggers, connectedhomeip's values
// (src/app/clusters/boolean-state-configuration-server/BooleanStateConfigurationTestEventTriggerHandler.h:27-28 at 043d5633; handler .cpp:24-32).
// A trigger carries them with its endpoint bits
// (contract.TestEventTriggerEndpointMask), which a handler clears before it
// compares them.
const (
	TriggerSensorTrigger   uint64 = 0x0080_0000_0000_0000
	TriggerSensorUntrigger uint64 = 0x0080_0000_0000_0001
)

var _ contract.TestEventTriggerHandler = (*Server)(nil)

// HandleTestEventTrigger implements [contract.TestEventTriggerHandler]: the
// server's own two triggers, its endpoint bits cleared first
// (BooleanStateConfigurationTestEventTriggerHandler.cpp:24-32 at 043d5633).
// SensorTrigger raises every enabled alarm
// ([Server.SetAllEnabledAlarmsActive]), SensorUntrigger clears the active and
// the suppressed alarms ([Server.ClearAllAlarms]), as connectedhomeip's
// all-clusters app does — the app on its endpoint 1, the server on its own
// (boolcfg-stub.cpp:27-49, endpoint 1 at :35 and
// BooleanStateConfigurationTestEventTriggerHandler.h:40); the app ignores the
// result of either call and reports the trigger handled, and so does the
// server. Any other trigger is not its
// ([contract.ErrUnknownTestEventTrigger]).
func (s *Server) HandleTestEventTrigger(ctx context.Context, trigger uint64) error {
	switch trigger &^ contract.TestEventTriggerEndpointMask {
	case TriggerSensorTrigger:
		_ = s.SetAllEnabledAlarmsActive(ctx)
	case TriggerSensorUntrigger:
		s.ClearAllAlarms(ctx)
	default:
		return fmt.Errorf("%w: BooleanStateConfiguration: 0x%016X", contract.ErrUnknownTestEventTrigger, trigger)
	}
	return nil
}
