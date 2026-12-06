// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package softwareupdate

import (
	"errors"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/datatype"
)

// Peer is a node's address on our fabric.
type Peer = exchange.PeerAddress

// Status is an update's status as the provider reports it — matter.js
// OtaUpdateStatus (OtaProgress.ts:16-25 at db91886c),
// cluster/core's OTAUpdateStatus.
type Status = mattercore.OTAUpdateStatus

// ProgressTimeout is how long an update may go without a status change or
// BDX activity before it counts as stalled — OTA_PROGRESS_TIMEOUT
// (OtaProgress.ts:14 at db91886c, Minutes(15)), the provider's too.
const ProgressTimeout = 15 * time.Minute

// ErrNotApplicable is a node that is not currently applicable for OTA
// updates — matter.js's OtaUpdateError of forceUpdate
// (SoftwareUpdateManager.ts:1486-1489 at db91886c).
var ErrNotApplicable = errors.New("softwareupdate: node is not currently applicable for OTA updates")

// ErrNoNode is a peer address no node has: [Manager.AddUpdateConsent] and
// [Manager.ForceUpdate] change nothing for it — matter.js's OtaUpdateError
// of #otaEndpointFor (SoftwareUpdateManager.ts:1574-1578 at db91886c), as
// for a node removed after the caller looked it up.
// It is an [ErrNotApplicable] too (errors.Is), as matter.js throws the one
// OtaUpdateError for both (C-24).
var ErrNoNode error = noNodeError{}

type noNodeError struct{}

func (noNodeError) Error() string { return "softwareupdate: no node has the peer address" }
func (noNodeError) Unwrap() error { return ErrNotApplicable }

// ErrMismatch is a consent whose vendor or product does not match the
// node — ImplementationError (SoftwareUpdateManager.ts:1584-1586 at
// db91886c).
var ErrMismatch = errors.New("softwareupdate: node does not match the given vendorId/productId")

// ErrTransferOptions is an invalid transfer option — assertTransferOptions
// (SoftwareUpdateManager.ts:66-76 at db91886c).
var ErrTransferOptions = errors.New("softwareupdate: invalid transfer options")

// Target names the update a consent applies to and how to transfer it —
// SoftwareUpdateManager.UpdateTarget (SoftwareUpdateManager.ts:2191-2208 at
// db91886c).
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
// (SoftwareUpdateManager.ts:1526-1536 at db91886c): 0 and nil leave the
// decision to the peer and its medium.
type TransferOptions struct {
	MaxBlockSize       *uint16
	AdditionalMrpDelay *time.Duration
}

// SoftwareUpdateInfo is an update found for a node — matter.js
// SoftwareUpdateInfo (SoftwareUpdateManager.ts:170-191 at db91886c).
type SoftwareUpdateInfo struct { //nolint:revive // matter.js's name (SoftwareUpdateInfo); UpdateInfo is the store's
	VendorID              datatype.VendorID
	ProductID             uint16
	SoftwareVersion       uint32
	SoftwareVersionString string
	ReleaseNotesURL       string
	SpecificationVersion  uint32
	// Source is SourceLocal, SourceProd or SourceTest.
	Source string
}

// PeerUpdate is a node with an update, as [Manager.QueryUpdates] returns it.
type PeerUpdate struct {
	Peer Peer
	Info SoftwareUpdateInfo
}

// PendingStatus is a queued update's state — PendingUpdateInfo.status
// (SoftwareUpdateManager.ts:193-216 at db91886c).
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
// (SoftwareUpdateManager.ts:193-216 at db91886c).
type PendingUpdate struct {
	Peer                  Peer
	VendorID              datatype.VendorID
	ProductID             uint16
	TargetSoftwareVersion uint32
	Status                PendingStatus
	// LastProgressStatus is the last status the provider reported; nil
	// before any.
	LastProgressStatus *Status
	// LastProgressUpdateTime is when the update last moved; zero while
	// queued.
	LastProgressUpdateTime time.Time
	// BDXTransferred and BDXDataLength are the transfer's progress of an
	// in-progress update; nil otherwise or while unknown.
	BDXTransferred, BDXDataLength *uint64
}

// AvailableDetails is what [Manager.UpdateExistsFor] offers a querying
// node — OtaUpdateAvailableDetails (SoftwareUpdateManager.ts:161-168 at
// db91886c).
type AvailableDetails struct {
	NewSoftwareVersion       uint32
	NewSoftwareVersionString string
	// Filename is the stored image (the file designator "ota/<filename>").
	Filename        string
	ConsentRequired bool
}

// ConsentState is the answer of a [Config].RequestConsent hook.
type ConsentState = mattercore.OTAConsentState

// QueryImageRequest is a requestor's QueryImage.
type QueryImageRequest = provdef.QueryImageRequest
