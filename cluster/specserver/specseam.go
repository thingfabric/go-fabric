// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver

import (
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specseam"
)

func init() {
	specseam.SetAttributesStored = func(server any, origin contract.Origin, values map[datatype.AttributeID]any, stored func()) error {
		s, ok := server.(*Server)
		if !ok {
			return fmt.Errorf("specserver: SetAttributesStored on %T, not a *specserver.Server", server)
		}
		return s.setAttributesStored(nil, origin, values, stored)
	}
}
