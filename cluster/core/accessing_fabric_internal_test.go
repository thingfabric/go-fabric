// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestNetworkCommissioningArmedForNeedsAPeer (Fable W7 C6 A60-R):
// network_commissioning_wifi.go and network_commissioning_thread.go
// armedFor. On a fail-safe armed over PASE the network commands of a
// subject that is not a peer read disarmed — FAILSAFE_REQUIRED — while a
// PASE subject's read armed.
func TestNetworkCommissioningArmedForNeedsAPeer(t *testing.T) {
	t.Parallel()
	armed := func() (datatype.FabricIndex, bool) { return 0, true }
	w := &WiFiNetworkCommissioning{failSafe: armed}
	n := &ThreadNetworkCommissioning{}
	n.AttachFailSafe(armed, nil)
	admits := func(ctx context.Context) bool { _, err := n.admit(ctx, "RemoveNetwork"); return err == nil }
	for name, s := range map[string]contract.Subject{
		"the node itself":                   contract.InternalSubject(),
		"no authentication":                 {},
		"no authentication naming fabric 1": {AuthMode: datatype.AuthModeNone, Fabric: 1},
	} {
		ctx := contract.WithSubject(context.Background(), s)
		if w.armedFor(ctx) || admits(ctx) {
			t.Errorf("%s reads the PASE-armed fail-safe as armed for it", name)
		}
	}
	pase := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	if !w.armedFor(pase) || !admits(pase) {
		t.Error("a PASE subject reads the PASE-armed fail-safe as disarmed")
	}
}
