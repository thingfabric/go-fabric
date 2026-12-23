// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import "context"

// HeldTimerContexts is the arming contexts the power-adjustment and the
// pause timer hold, for a test that a finished timer keeps none.
func HeldTimerContexts(s *DeviceEnergyManagementServer) (powerAdjust, pause context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.powerAdjustTimer.ctx, s.pauseTimer.ctx
}
