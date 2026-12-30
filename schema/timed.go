// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import "thingfabric.dev/go-fabric/datatype"

// Timed-interaction conformance (Matter §8.7). A command whose matter.js model
// element carries the "T" access quality (Access.Timed.Required — see
// ../matter.js/packages/model/src/aspects/Access.ts:38) must be invoked inside
// a Timed interaction. matter.js enforces this server-side in
// ../matter.js/packages/protocol/src/action/server/CommandInvokeResponse.ts:298-301:
//
//	if (limits.timed && !this.session.timed) { …; return #addStatus(…, Status.NeedsTimedInteraction); }
//
// i.e. a timed-required command received outside a valid timed window is
// rejected with NEEDS_TIMED_INTERACTION regardless of the InvokeRequest's own
// Timed flag.
//
// timedInvokePaths (timed_gen.go) is generated from parity/schema.json by
// script/generate_matter_schema.go: every request command of the snapshot
// whose effective access carries "timed". The endpoint dispatcher asks a
// cluster server implementing contract.ClusterDescription first (a generated
// definition answers from its own model); this table is the fallback for
// hand-written servers and for paths no server resolves.

// IsTimedInvoke reports whether the (cluster, command) pair is timed-required
// per the matter.js "T" access quality — it may only be invoked inside a Timed
// interaction. Mirrors matter.js Access.Timed.Required
// (CommandInvokeResponse.ts:298 `limits.timed`).
func (p *VersionProfile) IsTimedInvoke(clusterID datatype.ClusterID, commandID datatype.CommandID) bool {
	cmds, ok := p.facts().timedInvokePaths[clusterID]
	if !ok {
		return false
	}
	_, ok = cmds[commandID]
	return ok
}

// IsTimedWrite reports whether the (cluster, attribute) pair carries the
// timed access quality ("T") in its effective access — a client writes it
// inside a Timed interaction. Mirrors matter.js Write.ts:202
// (`result.timedRequest ||= attribute.schema.effectiveAccess.timed`);
// timedWritePaths (timed_gen.go) is generated from parity/schema.json the
// same way as timedInvokePaths. No attribute of the snapshot at the pin
// carries the quality, so the table is empty until one does.
func (p *VersionProfile) IsTimedWrite(clusterID datatype.ClusterID, attributeID datatype.AttributeID) bool {
	_, ok := p.facts().timedWritePaths[clusterID][attributeID]
	return ok
}
