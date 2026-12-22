// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/internal/coreseam"
)

// setDescriptorPartsList is cluster/core's hook (internal/coreseam, form
// V), asserted once here: bridge imports cluster/core, so its init has
// run. The bridge installs its live PartsList through it
// ([Bridge.installDefaultPartsListProviders]); the Descriptor has no
// public setter, so the list has one owner (review K6).
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var setDescriptorPartsList = coreseam.SetPartsListProvider.(func(*mattercore.Descriptor, func() []datatype.EndpointNumber))
