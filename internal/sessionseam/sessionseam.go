// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package sessionseam carries the one-way seam into the session table of
// secure/operational that is not public API: the install of a session
// under a chosen id, which only a test fixture may ask for. (The CASE
// responder's establishing session is public: Manager.OpenEstablishing
// under a Stake and Manager.CompleteEstablishment.)
//
// Direction of the edge: package secure/operational installs the hook from
// its init; the module's tests read it. The manager and the entry are
// threaded through in the hook's function type, held as any because this
// package must not import secure/operational — operational imports this
// one to install the hook.
//
// The public install takes a Stake (Manager.OpenEstablishing and its
// siblings), and no public install takes a bare id (review II,
// N3-findev-1, decisions 153, 159, 160): a production install under an id
// nobody staked is the defect the stake closes. A fixture that must name its
// session ids — a parity case that mirrors matter.js's ids, a test that
// keys an exchange by a known id — has no stake to hand over, so the
// install under a chosen id lives here, out of every consumer's reach.
package sessionseam

// OpenAt is func(m *operational.Manager, id datatype.SessionID, initiator
// bool, fabricIndex datatype.FabricIndex, localNodeID, peerNodeID
// datatype.NodeID, peerSessionID datatype.SessionID, peerCATs []uint32,
// keys sigma.SessionKeys) (*operational.Entry, error), in form V: held as
// any, its function type asserted once by each consumer at its own package
// initialisation. It installs a CASE session under id in m as
// Manager.OpenEstablishing followed by Manager.CompleteEstablishment
// (initiator false) or Manager.OpenFromSigmaAsInitiator (initiator true)
// does, but under the bare id, without checking a stake — a placeholder under id is
// overwritten, a live session under it closed — and returns the entry. A
// nil manager is an error. TEST SUPPORT ONLY: production code installs
// under a Stake. Set by secure/operational's init; nil until that package
// is linked.
var OpenAt any
