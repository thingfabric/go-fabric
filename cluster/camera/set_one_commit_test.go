// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package camera_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	avdef "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	chimedef "thingfabric.dev/go-fabric/cluster/spec/chime"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestSetAttributesIsOneCommit: one host set of two attributes of a
// camera server is one commit, one change told (F-db91886c-10).
// Requestor and Zones take one attribute each (CurrentSessions,
// Sensitivity): their set is of that one attribute.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	t.Run("AvSettings", func(t *testing.T) {
		t.Parallel()
		paritytest.SetIsOneCommit(t, "*camera.AvSettings", newAvSettings(t), map[uint32]any{
			avdef.AttrPanMin: int16(-170), avdef.AttrPanMax: int16(170),
		})
	})
	t.Run("AvStream", func(t *testing.T) {
		t.Parallel()
		a, _ := newChipAvStream(t)
		soft, _ := a.MatterRead(csdef.AttrSoftLivestreamPrivacyModeEnabled)
		hard, _ := a.MatterRead(csdef.AttrHardPrivacyModeOn)
		paritytest.SetIsOneCommit(t, "*camera.AvStream", a, map[uint32]any{
			csdef.AttrSoftLivestreamPrivacyModeEnabled: !soft.(bool), csdef.AttrHardPrivacyModeOn: !hard.(bool),
		})
	})
	t.Run("Chime", func(t *testing.T) {
		t.Parallel()
		paritytest.SetIsOneCommit(t, "*camera.Chime", newChime(t, newMockChime()), map[uint32]any{
			chimedef.AttrSelectedChime: uint8(2), chimedef.AttrEnabled: false,
		})
	})
	t.Run("Requestor", func(t *testing.T) {
		t.Parallel()
		paritytest.SetIsOneCommit(t, "*camera.Requestor", newRequestor(t, nil), map[uint32]any{
			wrdef.AttrCurrentSessions: []camera.WebRTCSession{makeSession()},
		})
	})
	t.Run("Zones", func(t *testing.T) {
		t.Parallel()
		z, _ := createEndpoint(t)
		paritytest.SetIsOneCommit(t, "*camera.Zones", z, map[uint32]any{zmdef.AttrSensitivity: uint8(4)})
	})
}
