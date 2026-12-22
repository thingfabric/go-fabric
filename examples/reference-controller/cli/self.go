// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cli

import (
	"context"
	"net"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
)

// The controller's own identity serves what a node of the fabric serves:
// the group and ota commands send group messages and serve OTA images as
// RootNodeID through controller.New's own tree (controller.Config.OTA,
// Controller.Groups) — matter.js's one controller node. Until phase 37 the
// tool ran a second node for both (the "own node"); its record migrates
// below.

// selfHooks are the seams a test replaces.
var selfHooks struct {
	advertiser func() mdns.Advertiser
	transport  func() groups.MulticastTransport
	// started learns the controller's node id and socket, as DNS-SD would
	// from its operational record.
	started func(nodeID datatype.NodeID, addr *net.UDPAddr)
}

// otaConfig is the OTA push the stack runs with: the image store. The
// serving command observes the statuses (SoftwareUpdates.Observe).
func (s *stack) otaConfig() *controller.OTAConfig {
	s.images = softwareupdate.NewImages(softwareupdate.ImagesConfig{Logger: s.e.log})
	return &controller.OTAConfig{
		Images: s.images, AllowLocalImages: true,
	}
}

// migrateSelfRecord moves the tool's record of its former own node under
// controller.New's key, which retires it (controller/ota_provider.go).
func migrateSelfRecord(ctx context.Context, st *store.Store) error {
	old, ok, err := st.GetSetting(ctx, store.Setting(selfKey))
	if err != nil || !ok {
		return err
	}
	if _, ok, err := st.GetSetting(ctx, store.Setting(ownNodeKey)); err != nil || ok {
		return err
	}
	if err := st.SetSetting(ctx, store.Setting(ownNodeKey), old); err != nil {
		return err
	}
	return st.DeleteSettings(ctx, store.Setting(selfKey))
}

// ownNodeKey is controller.New's settings key of the former own node.
const ownNodeKey = "controller.ownnode"
