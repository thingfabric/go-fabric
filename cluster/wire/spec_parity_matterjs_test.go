// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package wire_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSwitchEventsAreTheGeneratedPayloads round-trips the press payloads
// the Switch server emits through the definition's event decoders.
func TestSwitchEventsAreTheGeneratedPayloads(t *testing.T) {
	t.Parallel()
	spectest.RoundTripEvent(t, swdef.Definition(versiontest.Profile()), swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: 1})
	spectest.RoundTripEvent(t, swdef.Definition(versiontest.Profile()), swdef.EventLongPress, swdef.LongPressEvent{NewPosition: 1})
	spectest.RoundTripEvent(t, swdef.Definition(versiontest.Profile()), swdef.EventShortRelease, swdef.ShortReleaseEvent{PreviousPosition: 1})
	spectest.RoundTripEvent(t, swdef.Definition(versiontest.Profile()), swdef.EventLongRelease, swdef.LongReleaseEvent{PreviousPosition: 1})
}
