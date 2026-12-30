// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"fmt"
	"os"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/schema"
)

// buildOtaRequestor builds the root's OTA Software Update Requestor
// (ota.go:183-216 at b4ea1f96^) with the host's applier, which
// [Config.Validate] requires ([ErrOTAApplierRequired]).
func buildOtaRequestor(version *schema.VersionProfile, cfg *Config, st StorePort, connector mattercore.OTAProviderConnector, basicInfo *BasicInformationServer) (*OTARequestorServer, error) {
	ota := cfg.OTA
	if ota.Applier == nil {
		return nil, ErrOTAApplierRequired
	}
	if err := os.MkdirAll(ota.Dir, 0o750); err != nil {
		return nil, fmt.Errorf("ota download directory: %w", err)
	}
	rcfg := mattercore.OTARequestorConfig{
		Version:         version,
		NodeInformation: basicInfo.OTANodeInformation,
		Connector:       connector,
		Applier:         ota.Applier,
		Store:           st,
		DownloadDir:     ota.Dir,
		CanConsent:      ota.CanConsent,
		Logger:          cfg.Logger,
		TimeSource:      cfg.Clock,

		TransferProtocols: ota.TransferProtocols,
		HTTPClient:        ota.HTTPClient,
		MaxDownloadSize:   ota.MaxDownloadSize,
		HTTPSIdleTimeout:  ota.HTTPSIdleTimeout,

		AnnouncedUpdateQueryDelay: ota.AnnouncedUpdateQueryDelay,
	}
	return mattercore.NewOTASoftwareUpdateRequestor(rcfg)
}
