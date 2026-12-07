// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"fmt"
	"os"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/store"
)

// buildOtaRequestor builds the root's OTA Software Update Requestor
// (ota.go:183-216 at b4ea1f96^) with the host's applier, which
// [Config.Validate] requires ([ErrOTAApplierRequired]).
func buildOtaRequestor(cfg *Config, st store.Port, connector mattercore.OtaProviderConnector, basicInfo *mattercore.BasicInformation) (*mattercore.OTASoftwareUpdateRequestor, error) {
	ota := cfg.OTA
	if ota.Applier == nil {
		return nil, ErrOTAApplierRequired
	}
	if err := os.MkdirAll(ota.Dir, 0o750); err != nil {
		return nil, fmt.Errorf("ota download directory: %w", err)
	}
	rcfg := mattercore.OTARequestorConfig{
		NodeInformation: basicInfo.OtaNodeInformation,
		Connector:       connector,
		Applier:         ota.Applier,
		Store:           st,
		DownloadDir:     ota.Dir,
		CanConsent:      ota.CanConsent,
		Logger:          cfg.Logger,
		TimeSource:      cfg.Clock,

		TransferProtocols: ota.TransferProtocols,
		HTTPClient:        ota.HTTPClient,
		HTTPSMaxImageSize: ota.HTTPSMaxImageSize,
		HTTPSIdleTimeout:  ota.HTTPSIdleTimeout,
	}
	if d := ota.AnnouncedUpdateQueryDelay; d != nil {
		delay := *d
		rcfg.AnnouncedUpdateQueryDelay = &delay
	}
	return mattercore.NewOTASoftwareUpdateRequestor(rcfg)
}
