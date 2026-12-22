// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import "thingfabric.dev/go-fabric/controller/internal/updateseam"

// The update manager's view of the package's unexported helpers
// (controller/internal/updateseam).
func init() {
	updateseam.CheckInterval = CheckPolicy.interval
	updateseam.ValidateCheck = CheckPolicy.validate
	updateseam.Applicable = (*Images).applicable
}
