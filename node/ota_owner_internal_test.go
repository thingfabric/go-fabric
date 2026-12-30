// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

// TestBuildOtaRequestorTransferProtocols: OTAConfig's HTTPS fields reach the
// requestor — a list with HTTPS builds, a protocol the requestor cannot
// download over fails the build.
func TestBuildOtaRequestorTransferProtocols(t *testing.T) {
	t.Parallel()
	build := func(protocols ...OTADownloadProtocol) error {
		cfg := &Config{Surface: surface.Policies{Version: surface.Matter16}, OTA: &OTAConfig{
			Dir: filepath.Join(t.TempDir(), "ota"), Applier: nopOTAApplier{},
			TransferProtocols: protocols, HTTPClient: http.DefaultClient, MaxDownloadSize: 1 << 20, HTTPSIdleTimeout: time.Minute,
		}}
		_, err := buildOtaRequestor(versiontest.Profile(), cfg, nil, nil, &mattercore.BasicInformation{})
		return err
	}
	if err := build(OTADownloadBDXSynchronous, OTADownloadHTTPS); err != nil {
		t.Fatal(err)
	}
	if err := build(OTADownloadBDXSynchronous, OTADownloadProtocol(3)); err == nil {
		t.Fatal("a vendor-specific protocol built")
	}
}

type nopOTAApplier struct{}

func (nopOTAApplier) RequestUserConsent(context.Context, uint32, string) (bool, error) {
	return false, nil
}
func (nopOTAApplier) ApplyUpdate(context.Context, uint32, string) error { return nil }
