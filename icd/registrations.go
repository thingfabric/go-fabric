// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package icd

import (
	"thingfabric.dev/go-fabric/datatype"
)

// ClientType is a registration's client type (ClientTypeEnum,
// icd-management.element.ts:133-135).
type ClientType uint8

// The two client types.
const (
	// ClientPermanent is a client the device sends Check-Ins to.
	ClientPermanent ClientType = 0
	// ClientEphemeral is a client that gets no Check-In.
	ClientEphemeral ClientType = 1
)

// Registration is one registered Check-In client of the device on a
// fabric: the RegisteredClients entry and its ICDToken key. Mirrors
// matter.js FabricIcd.ts:281-286 (FabricIcd.Registration).
type Registration struct {
	CheckInNodeID    datatype.NodeID
	MonitoredSubject uint64
	Key              []byte
	ClientType       ClientType
}
