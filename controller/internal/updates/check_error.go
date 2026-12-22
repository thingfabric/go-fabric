// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// productCheckFailed is the [softwareupdate.ProductCheckError] of a product whose check
// for targets failed with err.
func productCheckFailed(vid datatype.VendorID, pid uint16, version uint32, targets []prepared, err error) error {
	pe := &softwareupdate.ProductCheckError{VendorID: vid, ProductID: pid, SoftwareVersion: version, Err: err}
	for _, t := range targets {
		pe.Peers = append(pe.Peers, t.peer)
	}
	return pe
}
