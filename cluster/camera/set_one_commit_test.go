// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	avdef "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	chimedef "thingfabric.dev/go-fabric/cluster/spec/chime"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/datatype"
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
		paritytest.SetIsOneCommit(t, "*camera.AvSettings", newAvSettings(t), map[datatype.AttributeID]any{
			avdef.AttrPanMin: int16(-170), avdef.AttrPanMax: int16(170),
		})
	})
	t.Run("AvStream", func(t *testing.T) {
		t.Parallel()
		a, _ := newChipAvStream(t)
		soft, _ := a.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), csdef.AttrSoftLivestreamPrivacyModeEnabled)
		hard, _ := a.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), csdef.AttrHardPrivacyModeOn)
		paritytest.SetIsOneCommit(t, "*camera.AvStream", a, map[datatype.AttributeID]any{
			csdef.AttrSoftLivestreamPrivacyModeEnabled: !soft.(bool), csdef.AttrHardPrivacyModeOn: !hard.(bool),
		})
	})
	t.Run("Chime", func(t *testing.T) {
		t.Parallel()
		paritytest.SetIsOneCommit(t, "*camera.Chime", newChime(t, newMockChime()), map[datatype.AttributeID]any{
			chimedef.AttrSelectedChime: uint8(2), chimedef.AttrEnabled: false,
		})
	})
	t.Run("Requestor", func(t *testing.T) {
		t.Parallel()
		paritytest.SetIsOneCommit(t, "*camera.Requestor", newRequestor(t, nil), map[datatype.AttributeID]any{
			wrdef.AttrCurrentSessions: []wrdef.WebRTCSessionStruct{makeSession()},
		})
	})
	t.Run("Zones", func(t *testing.T) {
		t.Parallel()
		z, _ := createEndpoint(t)
		paritytest.SetIsOneCommit(t, "*camera.Zones", z, map[datatype.AttributeID]any{zmdef.AttrSensitivity: uint8(4)})
	})
}
