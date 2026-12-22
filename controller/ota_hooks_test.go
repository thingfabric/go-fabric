// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"sync"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/internal/controllerseam"
)

// useOTAScript sets the script of a controller's OTA provider: the test
// seam controllerseam.UseOTAScript, asserted once at initialisation.
//
//nolint:errcheck,forcetypeassert // a seam of the wrong type is a build defect: it panics at initialisation, by design
var useOTAScript = controllerseam.UseOTAScript.(func(*controller.Controller, controllerseam.OTAScript))

// otaTestHooks are what a rig's case observes of the update manager and
// scripts of its provider, set in the case's edit of the OTA
// configuration (hooksOf) and installed by the rig once the controller is
// built: the script through the test seam, the observers through
// SoftwareUpdates.Observe.
type otaTestHooks struct {
	Script         controllerseam.OTAScript
	OnStatus       func(p exchange.PeerAddress, s core.OTAUpdateStatus, version uint32)
	OnUpdateFailed func(p exchange.PeerAddress)
}

// otaHooks are the hooks a case asked for, by the configuration it edited.
var otaHooks sync.Map // *controller.OTAConfig → *otaTestHooks

// hooksOf is the case's hooks of the OTA configuration o.
func hooksOf(o *controller.OTAConfig) *otaTestHooks {
	h, _ := otaHooks.LoadOrStore(o, &otaTestHooks{})
	return h.(*otaTestHooks) //nolint:forcetypeassert // only otaTestHooks are stored
}

// installHooks installs on c the hooks a case asked for on o.
func installHooks(c *controller.Controller, o *controller.OTAConfig) {
	v, ok := otaHooks.LoadAndDelete(o)
	if !ok {
		return
	}
	h := v.(*otaTestHooks) //nolint:forcetypeassert // only otaTestHooks are stored
	useOTAScript(c, h.Script)
	if h.OnStatus == nil && h.OnUpdateFailed == nil {
		return
	}
	c.SoftwareUpdates().Observe(func(_ context.Context, ev softwareupdate.UpdateEvent) {
		switch {
		case ev.Kind == softwareupdate.UpdateStatus && h.OnStatus != nil:
			h.OnStatus(ev.Peer, ev.Status, ev.Version)
		case ev.Kind == softwareupdate.UpdateFailed && h.OnUpdateFailed != nil:
			h.OnUpdateFailed(ev.Peer)
		}
	})
}
