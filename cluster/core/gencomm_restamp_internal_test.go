// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import "testing"

// SetCurrentFabric while no fail-safe is armed writes nothing (review II,
// R2-P6-fsm-1024).
func TestSetCurrentFabricWhileDisarmedWritesNoIndex(t *testing.T) {
	t.Parallel()
	g := &GeneralCommissioning{}
	g.Ctl().SetCurrentFabric(3)
	if g.failSafe.window != nil {
		t.Errorf("after a re-stamp while disarmed there is a window: %+v", *g.failSafe.window)
	}
}
