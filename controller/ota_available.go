// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/store"
)

// otaAvailableKey is the settings key the updates the update manager
// found are kept under, as JSON ([otaAvailableRecord]); no key is no
// update. [Controller.Erase] removes it with the rest of the settings.
const otaAvailableKey = "controller.ota.available"

// otaAvailableRecord is a kept update's JSON form: the peer, matter.js's
// SoftwareUpdateInfo (SoftwareUpdateManager.ts:170-191 at effbe2151), and
// what this module adds — the node's version the check found it against,
// when, and the last failed check of its product
// (BD-Matter-OTAManager-KnownUpdatesKept).
type otaAvailableRecord struct {
	FabricIndex           datatype.FabricIndex `json:"fabricIndex"`
	NodeID                datatype.NodeID      `json:"nodeId,string"`
	VendorID              datatype.VendorID    `json:"vendorId"`
	ProductID             uint16               `json:"productId"`
	SoftwareVersion       uint32               `json:"softwareVersion"`
	SoftwareVersionString string               `json:"softwareVersionString"`
	ReleaseNotesURL       string               `json:"releaseNotesUrl,omitempty"`
	SpecificationVersion  uint32               `json:"specificationVersion,omitempty"`
	Source                dcl.Source           `json:"source"`
	NodeSoftwareVersion   uint32               `json:"nodeSoftwareVersion"`
	CheckedAt             time.Time            `json:"checkedAt"`
	CheckFailedAt         time.Time            `json:"checkFailedAt,omitzero"`
	CheckError            string               `json:"checkError,omitempty"`
	// LedgerOnly is absent (false) in a record of a version without it:
	// found with the stored images, the conservative reading.
	LedgerOnly bool `json:"ledgerOnly,omitempty"`
}

// otaAvailable keeps the updates the update manager found in the
// controller's own store, under [otaAvailableKey] — the manager's
// [softwareupdate.AvailableUpdateStore]
// (BD-Matter-OTAManager-KnownUpdatesKept). An update names no secret: the
// key is not sealed. A value that is not the records' JSON is
// [softwareupdate.ErrAvailableUpdatesUnreadable].
type otaAvailable struct{ st *store.Store }

// Load implements [softwareupdate.AvailableUpdateStore].
func (o otaAvailable) Load(ctx context.Context) ([]softwareupdate.AvailableUpdate, error) {
	v, ok, err := o.st.GetSetting(ctx, store.Setting(otaAvailableKey))
	if err != nil || !ok {
		return nil, err
	}
	var recs []otaAvailableRecord
	if err := json.Unmarshal([]byte(v), &recs); err != nil {
		// The value is read already: whatever Unmarshal refuses — a
		// *json.SyntaxError, a *json.UnmarshalTypeError, a time a field's
		// UnmarshalJSON cannot parse — is the stored content's, for good.
		// Reported as unreadable, the manager drops it and overwrites the
		// key; GetSetting's error above is the store's, and stays one.
		return nil, fmt.Errorf("controller: OTA available updates %q: %w: %w", otaAvailableKey, softwareupdate.ErrAvailableUpdatesUnreadable, err)
	}
	out := make([]softwareupdate.AvailableUpdate, 0, len(recs))
	for i := range recs {
		r := &recs[i]
		out = append(out, softwareupdate.AvailableUpdate{
			Peer: client.PeerAddress{FabricIndex: r.FabricIndex, NodeID: r.NodeID},
			Info: softwareupdate.SoftwareUpdateInfo{
				VendorID: r.VendorID, ProductID: r.ProductID, SoftwareVersion: r.SoftwareVersion,
				SoftwareVersionString: r.SoftwareVersionString, ReleaseNotesURL: r.ReleaseNotesURL,
				SpecificationVersion: r.SpecificationVersion, Source: r.Source,
			},
			NodeSoftwareVersion: r.NodeSoftwareVersion, CheckedAt: r.CheckedAt,
			CheckFailedAt: r.CheckFailedAt, CheckError: r.CheckError, LedgerOnly: r.LedgerOnly,
		})
	}
	return out, nil
}

// Save implements [softwareupdate.AvailableUpdateStore]: no update removes
// the key.
func (o otaAvailable) Save(ctx context.Context, updates []softwareupdate.AvailableUpdate) error {
	if len(updates) == 0 {
		return o.st.DeleteSettings(ctx, store.Setting(otaAvailableKey))
	}
	recs := make([]otaAvailableRecord, 0, len(updates))
	for i := range updates {
		u := &updates[i]
		recs = append(recs, otaAvailableRecord{
			FabricIndex: u.Peer.FabricIndex, NodeID: u.Peer.NodeID,
			VendorID: u.Info.VendorID, ProductID: u.Info.ProductID, SoftwareVersion: u.Info.SoftwareVersion,
			SoftwareVersionString: u.Info.SoftwareVersionString, ReleaseNotesURL: u.Info.ReleaseNotesURL,
			SpecificationVersion: u.Info.SpecificationVersion, Source: u.Info.Source,
			NodeSoftwareVersion: u.NodeSoftwareVersion, CheckedAt: u.CheckedAt.UTC(),
			CheckFailedAt: u.CheckFailedAt.UTC(), CheckError: u.CheckError, LedgerOnly: u.LedgerOnly,
		})
	}
	b, err := json.Marshal(recs)
	if err != nil {
		return fmt.Errorf("controller: OTA available updates: %w", err)
	}
	return o.st.SetSetting(ctx, store.Setting(otaAvailableKey), string(b))
}
