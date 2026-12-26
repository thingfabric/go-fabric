// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"database/sql"
	"fmt"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/dcl/snapshot"
	"thingfabric.dev/go-fabric/store"
)

// OpenDB opens the SQLite database file at path for [Config].DB with the
// module's opener ([store.OpenSQLite]: the pure-Go driver, so a controller
// program imports no driver of its own; an escaped `file:` URI; foreign
// keys on, as the schemas' cascades need them on every pooled connection;
// a busy timeout of 5 s) plus the write-ahead log, the reference
// controller's settings. A file it creates is owner-only (0600): it holds
// the CA's root key, unencrypted unless [Config].Sealer seals it. The
// schemas are [New]'s to apply.
//
// The file is opened on first use — [New]'s schemas, which report a path
// that cannot be opened. The caller closes the database after the
// controller.
//
// matter.js keeps a controller's fabric and nodes in the StorageService
// of the controller's Environment: the constructor builds the Environment
// (packages/matter.js/src/CommissioningController.ts:341-353), and
// MatterController.create (:419-440, :436), called from
// #initializeController (:398-459), opens the controller's storage from
// it (packages/matter.js/src/MatterController.ts:177), and the node's
// store opens its own there with a "nodes" context
// (packages/node/src/storage/server/ServerNodeStore.ts:183-188), at
// 2fc8945be; the Go controller keeps them in the SQL database the host
// owns, so the opener is a convenience over database/sql with no matter.js
// counterpart of its own.
func OpenDB(path string) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: OpenDB needs a path", ErrConfiguration)
	}
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("controller: open %q: %w", path, err)
	}
	return db, nil
}

// ProductionTrust is [Trust] in [attestation.Production]: the trust store
// of a production controller for [Config].Attestation, the Product
// Attestation Authorities and Certification Declaration signers of the DCL
// snapshot embedded in the module (controller/dcl/snapshot, the production
// set), and nothing else until the host adds to it ([Trust]). It reaches no
// network: a controller that also
// asks the online ledger layers a dcl.CertificateStore over it with
// attestation.Trust.
func ProductionTrust(opts TrustOptions) (*TrustStore, error) {
	return Trust(attestation.Production, opts)
}

// Trust is the trust store of mode for [Config].Attestation, built on the
// DCL snapshot embedded in the module (controller/dcl/snapshot, the
// production set) — attestation.Trust(mode, snapshot, nil, opts):
//
//   - [attestation.Production]: the snapshot's Product Attestation
//     Authorities and Certification Declaration signers;
//   - [attestation.Development]: those and the CSA test PAAs
//     (attestation.TestStore), so a device in development attests too —
//     the store's AcceptsTestCertificates is true;
//   - [attestation.None]: no chain is checked (the commissioner's
//     DclServiceUnavailable warning); the snapshot is not read.
//
// The host adds to the store what it knows itself, before the controller is
// built or while it runs: revocation sets
// (attestation.TrustStore.InstallRevocationSet) and Product Attestation
// Authorities (attestation.TrustStore.AddPAA). Neither survives the store.
//
// It reaches no network: a controller that also asks the online ledger
// layers a dcl.CertificateStore over it with attestation.Trust. A snapshot
// entry that does not load is an error in either mode (wrapping
// snapshot.ErrMalformed); the store returned beside it holds the entries
// loaded until then. A mode attestation.ParseTrustMode does not name — the
// zero TrustMode among them — is an [ErrConfiguration] and no store. A host with a trust flag reads it with
// attestation.ParseTrustMode and hands the mode here.
//
// It mirrors the trust of matter.js's DclCertificateService
// (packages/protocol/src/dcl/DclCertificateService.ts at 2fc8945be):
// #fetchCertificates always loads the production ledger's set and adds the
// test ledger's on top with fetchTestCertificates (:1209-1218), and
// acceptsTestCertificates follows that option (:510-511), as
// attestation.Trust documents.
func Trust(mode TrustMode, opts TrustOptions) (*TrustStore, error) {
	return trustFrom(mode, opts, snapshot.Embedded)
}

// trustFrom is [Trust] over the snapshot load gives (the test seam for a
// malformed snapshot).
func trustFrom(mode TrustMode, opts TrustOptions, load func() (*snapshot.Snapshot, error)) (*TrustStore, error) {
	switch mode {
	case attestation.None:
		return attestation.Trust(mode, nil, nil, opts)
	case attestation.Production, attestation.Development:
	default:
		return nil, fmt.Errorf("%w: trust mode %v", ErrConfiguration, mode)
	}
	s, err := load()
	if s == nil {
		return nil, fmt.Errorf("controller: DCL snapshot: %w", err)
	}
	trust, terr := attestation.Trust(mode, s, nil, opts)
	if terr != nil {
		return nil, terr
	}
	if err != nil {
		return trust, fmt.Errorf("controller: DCL snapshot: %w", err)
	}
	return trust, nil
}
