// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package jointfabric

import "thingfabric.dev/go-fabric/datatype"

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/joint-fabric-administrator-server/JCMAttemptOwner.h.

// jcmAttempt is the joint commissioning in progress: the fabric whose
// AnnounceJointFabricAdministrator began it. The commands after the
// announcement run under that fabric's fail-safe, so its end is the
// attempt's: CommissioningComplete keeps what the attempt recorded, the
// expiry discards it. Before the fail-safe is armed nothing else ends an
// attempt; a failed verification does, and an attempt whose fabric never
// arms one gives way to the next fabric's. Mirrors JCMAttemptOwner
// (JCMAttemptOwner.h:54-126 at 043d5633).
type jcmAttempt struct {
	fabric  datatype.FabricIndex
	running bool
}

// begin makes fabric the owner.
func (o *jcmAttempt) begin(fabric datatype.FabricIndex) { o.fabric, o.running = fabric, true }

func (o *jcmAttempt) ownedBy(fabric datatype.FabricIndex) bool {
	return o.running && o.fabric == fabric
}

// open reports whether fabric may announce: no attempt runs, or its own.
func (o *jcmAttempt) open(fabric datatype.FabricIndex) bool { return !o.running || o.fabric == fabric }

// end ends the attempt when it is fabric's and reports whether it was.
func (o *jcmAttempt) end(fabric datatype.FabricIndex) bool {
	if !o.ownedBy(fabric) {
		return false
	}
	*o = jcmAttempt{}
	return true
}

// verificationFailed ends fabric's attempt when its fail-safe is not armed.
// An armed one means the announcement repeated one that had succeeded: the
// fail-safe's end is still to come.
func (o *jcmAttempt) verificationFailed(fabric datatype.FabricIndex, armed bool) bool {
	return !armed && o.end(fabric)
}

// giveWay ends an attempt nothing else would end: its fabric's fail-safe is
// not armed and no announcement is being verified.
func (o *jcmAttempt) giveWay(armed, verifying bool) bool {
	return !armed && !verifying && o.end(o.fabric)
}
