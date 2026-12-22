// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package pump_test

import (
	"errors"
	"testing"

	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"

	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/datatype"
)

// TestUnknownEventNamesTheEvent (R2-P6-err-1590): ErrUnknownEvent names
// the event id the definition lacks.
func TestUnknownEventNamesTheEvent(t *testing.T) {
	t.Parallel()
	_, err := pump.New(pump.Config{Source: &device{}, Features: pumpdef.FeatureConstantFlow, Events: []datatype.EventID{0x11}})
	if !errors.Is(err, pump.ErrUnknownEvent) || err.Error() != "pump: not a PumpConfigurationAndControl event: 0x11" {
		t.Errorf("unknown event: %v", err)
	}
}
