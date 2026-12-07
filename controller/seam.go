// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import "thingfabric.dev/go-fabric/internal/controllerseam"

// The controller's test seams (internal/controllerseam).
func init() {
	controllerseam.UseOTAScript = func(c *Controller, s controllerseam.OTAScript) {
		if m := c.ota.Load(); m != nil {
			m.SetScript(s)
		}
	}
}
