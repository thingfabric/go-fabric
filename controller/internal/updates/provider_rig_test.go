// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"testing"

	"thingfabric.dev/go-fabric/bdx"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// providerOf builds the OTA provider the controller builds over the
// manager (controller/ota_provider.go newOTAProvider), with src as its
// image catalogue and r as its BDX responder.
func providerOf(t *testing.T, r *managerRig, src mattercore.OTAImageSource, responder *bdx.Responder) *mattercore.OTAProvider {
	t.Helper()
	pc := r.m.ProviderConfig()
	p, err := mattercore.NewOTAProvider(mattercore.OTAProviderConfig{
		Version:     versiontest.Profile(),
		ImageSource: src, Consent: pc.Consent, Manager: pc.Manager, ApplyDelay: pc.ApplyDelay,
		BDX: responder, NodeID: func(datatype.FabricIndex) (datatype.NodeID, bool) { return 1, true },
		Clock: r.clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	if responder != nil {
		r.m.SetBDX(responder)
	}
	return p
}
