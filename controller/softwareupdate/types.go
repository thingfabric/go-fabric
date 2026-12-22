// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package softwareupdate

import (
	"errors"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
)

// ProgressTimeout is how long an update may go without a status change or
// BDX activity before it counts as stalled — OTA_PROGRESS_TIMEOUT
// (OtaProgress.ts:14 at effbe2151, Minutes(15)), the provider's too.
const ProgressTimeout = 15 * time.Minute

// ErrNotApplicable is a node no update can be sent to at the moment, or not
// the one asked for — matter.js's OtaUpdateError of forceUpdate
// (SoftwareUpdateManager.ts:1486-1489 at effbe2151).
var ErrNotApplicable = errors.New("softwareupdate: the node takes no such update now")

// ErrNoNode is a peer address no node has, also when the caller found a node
// there and it was removed since: [Manager.AddUpdateConsent] and
// [Manager.ForceUpdate] change nothing for it — matter.js's OtaUpdateError of
// #otaEndpointFor (SoftwareUpdateManager.ts:1574-1578 at effbe2151). It is an
// [ErrNotApplicable] too (errors.Is), as matter.js throws the one
// OtaUpdateError for both (C-24).
var ErrNoNode error = noNodeError{}

type noNodeError struct{}

func (noNodeError) Error() string { return "softwareupdate: no node at this peer address" }
func (noNodeError) Unwrap() error { return ErrNotApplicable }

// ErrMismatch is a consent whose vendor or product does not match the
// node — ImplementationError (SoftwareUpdateManager.ts:1584-1586 at
// effbe2151).
var ErrMismatch = errors.New("softwareupdate: node does not match the given vendorId/productId")

// ErrTransferOptions is an invalid transfer option — assertTransferOptions
// (SoftwareUpdateManager.ts:66-76 at effbe2151).
var ErrTransferOptions = errors.New("softwareupdate: invalid transfer options")

// Target is an update to consent to: the node's vendor and product, the
// version, and the BDX options of its transfer —
// SoftwareUpdateManager.UpdateTarget (SoftwareUpdateManager.ts:2207-2224 at
// effbe2151).
type Target struct {
	VendorID              datatype.VendorID
	ProductID             uint16
	TargetSoftwareVersion uint32
	// MaxBDXBlockSize caps the block size of this transfer over
	// [Config].MaxBDXBlockSize; nil falls back to it. It must be positive.
	MaxBDXBlockSize *uint16
	// BDXAdditionalMrpDelay is the transfer's MRP margin over
	// [Config].BDXAdditionalMrpDelay; nil falls back to it. It must not
	// be negative.
	BDXAdditionalMrpDelay *time.Duration
}

// TransferOptions are a peer's BDX options — bdxTransferOptionsFor
// (SoftwareUpdateManager.ts:1526-1536 at effbe2151): with 0 and nil the peer
// and its medium decide.
type TransferOptions struct {
	MaxBlockSize       *uint16
	AdditionalMrpDelay *time.Duration
}

// SoftwareUpdateInfo is an update found for a node — matter.js
// SoftwareUpdateInfo (SoftwareUpdateManager.ts:170-191 at effbe2151).
type SoftwareUpdateInfo struct { //nolint:revive // matter.js's name (SoftwareUpdateInfo); UpdateInfo is the store's
	VendorID              datatype.VendorID
	ProductID             uint16
	SoftwareVersion       uint32
	SoftwareVersionString string
	ReleaseNotesURL       string
	SpecificationVersion  uint32
	Source                dcl.Source
}

// PeerUpdate is a node with an update, as [Manager.QueryUpdates] returns it.
type PeerUpdate struct {
	Peer exchange.PeerAddress
	Info SoftwareUpdateInfo
}

// PendingStatus is a queued update's state — PendingUpdateInfo.status
// (SoftwareUpdateManager.ts:193-216 at effbe2151).
type PendingStatus string

// The pending statuses.
const (
	// PendingQueued waits for its turn; no announcement was sent yet.
	PendingQueued PendingStatus = "queued"
	// PendingInProgress was announced to the node; the manager waits for it.
	PendingInProgress PendingStatus = "in-progress"
	// PendingStalled had no status change and no BDX activity within
	// [ProgressTimeout]; it is reset and retried.
	PendingStalled PendingStatus = "stalled"
)

// PendingUpdate is one entry of [Manager.QueuedUpdates] — PendingUpdateInfo
// (SoftwareUpdateManager.ts:193-216 at effbe2151).
type PendingUpdate struct {
	Peer                  exchange.PeerAddress
	VendorID              datatype.VendorID
	ProductID             uint16
	TargetSoftwareVersion uint32
	Status                PendingStatus
	// LastProgressStatus is the last status the provider reported; nil
	// before any.
	LastProgressStatus *mattercore.OTAUpdateStatus
	// LastProgressUpdateTime is when the update last moved; zero while
	// queued.
	LastProgressUpdateTime time.Time
	// BDXTransferred and BDXDataLength are the transfer's progress of an
	// in-progress update; nil otherwise or while unknown.
	BDXTransferred, BDXDataLength *uint64
}

// AvailableDetails is what [Manager.UpdateExistsFor] offers a querying
// node — OtaUpdateAvailableDetails (SoftwareUpdateManager.ts:161-168 at
// effbe2151).
type AvailableDetails struct {
	NewSoftwareVersion       uint32
	NewSoftwareVersionString string
	// Filename is the stored image (the file designator "ota/<filename>").
	Filename        string
	ConsentRequired bool
}
