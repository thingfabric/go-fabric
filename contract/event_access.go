// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import "thingfabric.dev/go-fabric/datatype"

// EventAccess is the access a server states for one of its events
// ([ClusterDescription].EventAccess).
type EventAccess struct {
	// ReadPrivilege is the privilege a read of the event needs, a
	// requirement level ([datatype.Privilege.IsRequirement]); zero states
	// none.
	ReadPrivilege datatype.Privilege
	// FabricSensitive marks an event whose record goes to the fabric it
	// states alone ("S" in the cluster's schema). The payload states the
	// fabric ([FabricEvent]); a record without one goes to nobody.
	FabricSensitive bool
}
