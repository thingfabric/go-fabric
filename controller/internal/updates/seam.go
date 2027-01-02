// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/controller/internal/updateseam"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// The value package's helpers the manager shares, read from the seam
// controller/softwareupdate's init filled; the package imports
// controller/softwareupdate, so that init has run. A helper of the wrong
// type panics here, at initialisation.
//
//nolint:errcheck,forcetypeassert // a helper of the wrong type is a build defect: it panics at initialisation, by design
var (
	checkInterval = updateseam.CheckInterval.(func(softwareupdate.CheckPolicy) (time.Duration, bool))
	validateCheck = updateseam.ValidateCheck.(func(softwareupdate.CheckPolicy) error)
	applicable    = updateseam.Applicable.(func(*softwareupdate.Images, context.Context, datatype.VendorID, uint16, uint32, softwareupdate.ModeSet) ([]softwareupdate.StoredImage, []*softwareupdate.UnreadableImageError, error))
)
