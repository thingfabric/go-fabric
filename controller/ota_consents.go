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
	"thingfabric.dev/go-fabric/store"
)

// otaConsentsKey is the settings key the update manager's consents are
// kept under, as JSON ([otaConsentRecord]); no key is no consent.
// [Controller.Erase] removes it with the rest of the settings.
const otaConsentsKey = "controller.ota.consents"

// otaConsentRecord is a stored consent's JSON form — matter.js's
// UpdateConsent: the peer, the update target and failedAt
// (SoftwareUpdateManager.ts:82-85 at effbe2151).
type otaConsentRecord struct {
	FabricIndex           datatype.FabricIndex `json:"fabricIndex"`
	NodeID                datatype.NodeID      `json:"nodeId,string"`
	VendorID              datatype.VendorID    `json:"vendorId"`
	ProductID             uint16               `json:"productId"`
	TargetSoftwareVersion uint32               `json:"targetSoftwareVersion"`
	MaxBDXBlockSize       *uint16              `json:"maxBdxBlockSize,omitempty"`
	BDXAdditionalMrpDelay *time.Duration       `json:"bdxAdditionalMrpDelayNs,omitempty"`
	FailedAt              time.Time            `json:"failedAt,omitzero"`
}

// otaConsents keeps the update manager's consents in the controller's
// own store, under [otaConsentsKey] — the manager's
// [softwareupdate.ConsentStore] (BD-Matter-OTAManager-ConsentsPersist).
// A consent names no secret: the key is not sealed.
type otaConsents struct{ st *store.Store }

// Load implements [softwareupdate.ConsentStore].
func (o otaConsents) Load(ctx context.Context) ([]softwareupdate.StoredConsent, error) {
	v, ok, err := o.st.GetSetting(ctx, store.Setting(otaConsentsKey))
	if err != nil || !ok {
		return nil, err
	}
	var recs []otaConsentRecord
	if err := json.Unmarshal([]byte(v), &recs); err != nil {
		return nil, fmt.Errorf("controller: OTA consents %q: %w: %w", otaConsentsKey, softwareupdate.ErrConsentsUnreadable, err)
	}
	out := make([]softwareupdate.StoredConsent, 0, len(recs))
	for _, r := range recs {
		out = append(out, softwareupdate.StoredConsent{
			Peer: client.PeerAddress{FabricIndex: r.FabricIndex, NodeID: r.NodeID},
			Target: OTATarget{
				VendorID: r.VendorID, ProductID: r.ProductID, TargetSoftwareVersion: r.TargetSoftwareVersion,
				MaxBDXBlockSize: r.MaxBDXBlockSize, BDXAdditionalMrpDelay: r.BDXAdditionalMrpDelay,
			},
			FailedAt: r.FailedAt,
		})
	}
	return out, nil
}

// Save implements [softwareupdate.ConsentStore]: no consent removes the
// key.
func (o otaConsents) Save(ctx context.Context, consents []softwareupdate.StoredConsent) error {
	if len(consents) == 0 {
		return o.st.DeleteSettings(ctx, store.Setting(otaConsentsKey))
	}
	recs := make([]otaConsentRecord, 0, len(consents))
	for _, c := range consents {
		recs = append(recs, otaConsentRecord{
			FabricIndex: c.Peer.FabricIndex, NodeID: c.Peer.NodeID,
			VendorID: c.Target.VendorID, ProductID: c.Target.ProductID, TargetSoftwareVersion: c.Target.TargetSoftwareVersion,
			MaxBDXBlockSize: c.Target.MaxBDXBlockSize, BDXAdditionalMrpDelay: c.Target.BDXAdditionalMrpDelay,
			FailedAt: c.FailedAt.UTC(),
		})
	}
	b, err := json.Marshal(recs)
	if err != nil {
		return fmt.Errorf("controller: OTA consents: %w", err)
	}
	return o.st.SetSetting(ctx, store.Setting(otaConsentsKey), string(b))
}
