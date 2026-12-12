// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"fmt"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/internal/controllerseam"
)

// The controller's test seams (internal/controllerseam).
func init() {
	controllerseam.UseOTAScript = func(c *Controller, s controllerseam.OTAScript) {
		if m := c.ota.Load(); m != nil {
			m.SetScript(s)
		}
	}
	controllerseam.StackOf = func(v any) controllerseam.Stack {
		c, ok := v.(*Controller)
		if !ok {
			panic(fmt.Sprintf("controllerseam: %T is not a *controller.Controller", v))
		}
		c.closeMu.RLock()
		defer c.closeMu.RUnlock()
		if c.closed {
			return controllerseam.Stack{}
		}
		return controllerseam.Stack{CA: c.authority, Exchanges: c.mgr, Names: c.names, Subscriptions: c.subs, Resumption: c.resumption}
	}
	controllerseam.EditRegistry = func(v any, edit func(*client.RegistryConfig)) {
		cfg, ok := v.(*Config)
		if !ok {
			panic(fmt.Sprintf("controllerseam: %T is not a *controller.Config", v))
		}
		cfg.editRegistry = edit
	}
}
