// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package camera

import (
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specseam"
)

// setAttributesStored is cluster/specserver's Set with a stored step
// (internal/specseam, form V), asserted once here: this package imports
// cluster/specserver, so its init has run. The camera servers keep their
// session tables with it (PR 1 review M1, decisions 682, 689).
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var setAttributesStored = specseam.SetAttributesStored.(func(*specserver.Server, contract.Origin, specserver.Patch, func()) error)
