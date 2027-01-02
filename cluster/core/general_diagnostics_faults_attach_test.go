// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"slices"
	"testing"

	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// lateFaultHost is a fault port whose faults change while the server
// subscribes, before the subscription is in place: the notification of
// that change reaches nobody.
type lateFaultHost struct {
	faultHost
	late contract.Faults
}

func (h *lateFaultHost) OnMatterValueChanged(cb func(context.Context)) func() {
	h.mu.Lock()
	h.faults = h.late
	h.mu.Unlock()
	return h.faultHost.OnMatterValueChanged(cb)
}

// TestGeneralDiagnosticsFaultsChangedWhileAttaching: a fault the host registers
// while the server attaches its Faults port — between a read of the lists and
// the subscription — is served, not lost until the host's next notification.
func TestGeneralDiagnosticsFaultsChangedWhileAttaching(t *testing.T) {
	t.Parallel()
	sensor := uint8(gendiagdef.HardwareFaultSensor)
	host := &lateFaultHost{late: contract.Faults{Hardware: []uint8{sensor}}}
	g := mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Faults: host}))
	t.Cleanup(func() { _ = g.Stop(context.Background()) })
	settle(t, g)
	if got := readFaults(t, g, gendiagAttrActiveHardwareFaults); !slices.Equal(got, []uint8{sensor}) {
		t.Fatalf("ActiveHardwareFaults %v, want the fault registered while the server attached", got)
	}
}
