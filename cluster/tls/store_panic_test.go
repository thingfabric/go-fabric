// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tls_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	tcldef "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	hostpanic "thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiontest"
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

// lateStore is a mapStore that writes and then fails while fails is set.
type lateStore struct {
	mapStore
	fails, panics atomic.Bool
}

func (s *lateStore) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	err := s.mapStore.SetSetting(ctx, key, value)
	if s.fails.Load() {
		if s.panics.Load() {
			panic("the store is broken")
		}
		return errors.New("written, and then failed")
	}
	return err
}

// TestARefusedCertificateIsNotBackAfterARestart: the store wrote the certificate before it
// failed, so the command is refused and the store holds it. The next command saves the
// tables again although it changes nothing, and a restart finds no such certificate. A
// save that goes on failing leaves that command its own outcome.
func TestARefusedCertificateIsNotBackAfterARestart(t *testing.T) {
	t.Parallel()
	for name, panics := range map[string]bool{"an error": false, "a panic": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &lateStore{}
			st.panics.Store(panics)
			stored := func(cfg *tls.CertificateManagementConfig) { cfg.Store = st }
			c, _ := newCerts(t, stored)
			ctx := peer(datatype.FabricIndex(testFabric))
			find := func(c *tls.CertificateManagement) error {
				_, err := c.MatterInvoke(ctx, tcmdef.CmdFindRootCertificate, tcmdef.FindRootCertificateRequest{Caid: spec.NullOf[uint16]()})
				return err
			}
			st.fails.Store(true)
			if _, err := c.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate, tcmdef.ProvisionRootCertificateRequest{Certificate: testCertificate(t, 1), Caid: spec.NullOf[uint16]()}); err == nil {
				t.Fatal("the certificate was provisioned over a store that failed")
			}
			if again, _ := newCerts(t, stored); find(again) != nil {
				t.Error("the store does not hold the refused certificate: the case is not the one meant")
			}
			wantStatus(t, "FindRootCertificate while the store fails", find(c), contract.StatusNotFound)
			st.fails.Store(false)
			wantStatus(t, "FindRootCertificate", find(c), contract.StatusNotFound)
			again, _ := newCerts(t, stored)
			wantStatus(t, "FindRootCertificate after a restart", find(again), contract.StatusNotFound)
		})
	}
}

// TestARefusedEndpointIsNotBackAfterARestart: as for a certificate, and the removal of the
// fabric brings the store up to date as well.
func TestARefusedEndpointIsNotBackAfterARestart(t *testing.T) {
	t.Parallel()
	for name, next := range map[string]func(ctx context.Context, m *tls.ClientManagement) error{
		"the next command": func(ctx context.Context, m *tls.ClientManagement) error {
			_, err := m.MatterInvoke(ctx, tcldef.CmdFindEndpoint, tcldef.FindEndpointRequest{EndpointId: 0})
			if statusOf(err) != contract.StatusNotFound {
				return err
			}
			return nil
		},
		"the fabric's removal": func(ctx context.Context, m *tls.ClientManagement) error {
			return m.MatterDropFabric(ctx, datatype.FabricIndex(testFabric))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &lateStore{}
			var root uint16
			start := func() *tls.ClientManagement {
				certs, _ := newCerts(t)
				root = provisionRoot(t, certs, testCertificate(t, 1))
				m, err := tls.NewClientManagement(context.Background(), tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: testMaxProvisioned, Certificates: certs, Store: st})
				if err != nil {
					t.Fatal(err)
				}
				return m
			}
			m := start()
			ctx := peer(datatype.FabricIndex(testFabric))
			st.fails.Store(true)
			if _, err := m.MatterInvoke(ctx, tcldef.CmdProvisionEndpoint, provisionRequest(root)); err == nil {
				t.Fatal("the endpoint was provisioned over a store that failed")
			}
			st.fails.Store(false)
			if got := start().MatterHeldFabrics(); len(got) != 1 {
				t.Errorf("the store holds the endpoints of %v: the case is not the one meant", got)
			}
			if err := next(ctx, m); err != nil {
				t.Fatal(err)
			}
			if got := start().MatterHeldFabrics(); len(got) != 0 {
				t.Errorf("endpoints of %v after a restart, want none", got)
			}
		})
	}
}
