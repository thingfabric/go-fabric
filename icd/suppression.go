// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package icd

import (
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/aclsubject"
)

// CATSubject is the subject id of a CASE Authenticated Tag.
func CATSubject(cat uint32) uint64 { return aclsubject.OfCAT(cat) }

// SubscriptionSubject is the subject of a session that holds at least one
// subscription: its peer node id and the CASE Authenticated Tags of its
// certificate. Mirrors matter.js IcdCheckInSuppression.ts:13-16
// (SubscriptionSubject).
type SubscriptionSubject struct {
	NodeID datatype.NodeID
	CATs   []uint32
}

// MonitoredSubjectCovered reports whether a subscription subject matches a
// registration's monitored subject, by node id or by CAT. A covered
// registration gets no Check-In: its client already hears from the device
// (Core §9.16.5.3.2). The match is the access control's
// ([aclsubject.Covers]): a monitored tag of version 0 is covered by nobody, so
// its client gets the Check-In (BD-Matter-ACL-CATVersionZero).
//
// Mirrors matter.js IcdCheckInSuppression.ts:24-36 (isMonitoredSubjectCovered).
func MonitoredSubjectCovered(monitoredSubject uint64, subjects []SubscriptionSubject) bool {
	return slices.ContainsFunc(subjects, func(s SubscriptionSubject) bool {
		return aclsubject.Covers(monitoredSubject, s.NodeID, s.CATs)
	})
}

// SubscriptionSubjects is the device's view of the CASE sessions on one
// fabric that hold an active subscription — matter.js's
// activeSubscriptionSubjects (IcdCheckInSuppression.ts:39-53) over its
// session manager. A closing session is left out by the implementation, so
// it cannot suppress a Check-In the client needs. The bridge implements it
// over its subscription manager.
type SubscriptionSubjects func(fabricIndex datatype.FabricIndex) []SubscriptionSubject
