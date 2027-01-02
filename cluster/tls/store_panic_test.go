// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tls_test

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	hostpanic "thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/store"
)

// panickingStore is a mapStore whose writes panic while broken is set.
type panickingStore struct {
	mapStore
	broken atomic.Bool
}

func (s *panickingStore) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	if s.broken.Load() {
		panic("the store is broken")
	}
	return s.mapStore.SetSetting(ctx, key, value)
}

// TestACertificateTheStorePanickedOverIsNotProvisioned: the command fails, no root
// certificate is found after it, and the next one is provisioned under the first id.
func TestACertificateTheStorePanickedOverIsNotProvisioned(t *testing.T) {
	t.Parallel()
	st := &panickingStore{}
	c, _ := newCerts(t, func(cfg *tls.CertificateManagementConfig) { cfg.Store = st })
	ctx := peer(datatype.FabricIndex(testFabric))
	provision := tcmdef.ProvisionRootCertificateRequest{Certificate: testCertificate(t, 1), Caid: spec.NullOf[uint16]()}
	st.broken.Store(true)
	if _, err := c.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate, provision); !hostpanic.Panicked(err) {
		t.Errorf("answered %v, want the store's panic", err)
	}
	st.broken.Store(false)
	_, err := c.MatterInvoke(ctx, tcmdef.CmdFindRootCertificate, tcmdef.FindRootCertificateRequest{Caid: spec.NullOf[uint16]()})
	wantStatus(t, "FindRootCertificate after the panic", err, contract.StatusNotFound)
	r, err := invoke[tcmdef.ProvisionRootCertificateResponse](ctx, t, c, tcmdef.CmdProvisionRootCertificate, provision)
	if err != nil || r.Caid != 0 {
		t.Errorf("the next certificate: id %d, %v; want id 0", r.Caid, err)
	}
}
