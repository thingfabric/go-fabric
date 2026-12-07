// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver

import (
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specseam"
)

func init() {
	specseam.SetAttributesStored = setAttributesStoredFor
}

// setAttributesStoredFor is the Set with a stored step the camera servers
// keep their session tables with (internal/specseam.SetAttributesStored).
func setAttributesStoredFor(s *Server, origin contract.Origin, patch Patch, stored func()) error {
	return s.setAttributesStored(nil, origin, patch.AttributeValues(), stored)
}
