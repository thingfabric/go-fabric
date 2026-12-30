// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Copyright 2025 Matter Authors, Apache-2.0.

// Rules of the TLS servers beside the ported cases of chip's unit tests,
// each against connectedhomeip's TLSCertificateManagementCluster.cpp,
// TLSClientManagementCluster.cpp or the example delegates.
package tls_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	tcldef "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// mapStore is a Store in memory.
type mapStore struct {
	mu      sync.Mutex
	m       map[string]string
	failSet bool
}

func (s *mapStore) GetSetting(_ context.Context, key store.SettingKey) (value string, ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok = s.m[key.Name()]
	return value, ok, nil
}

func (s *mapStore) SetSetting(_ context.Context, key store.SettingKey, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSet {
		return errors.New("disk full")
	}
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[key.Name()] = value
	return nil
}

// TestConfigRefusals holds the bounds chip's constructors check
// (TLSCertificateManagementCluster.cpp:67-79,
// TLSClientManagementCluster.cpp:58-67 at 043d5633).
func TestConfigRefusals(t *testing.T) {
	keys := &mockKeys{}
	for _, cfg := range []tls.CertificateManagementConfig{
		{Version: versiontest.Profile(), MaxRootCertificates: 4, MaxClientCertificates: 5, Port: keys},
		{Version: versiontest.Profile(), MaxRootCertificates: 5, MaxClientCertificates: 4, Port: keys},
	} {
		if _, err := tls.NewCertificateManagement(context.Background(), cfg); !errors.Is(err, tls.ErrCertificateConfig) {
			t.Fatalf("%+v: %v", cfg, err)
		}
	}
	if _, err := tls.NewCertificateManagement(context.Background(), tls.CertificateManagementConfig{Version: versiontest.Profile(), MaxRootCertificates: 5, MaxClientCertificates: 5}); !errors.Is(err, tls.ErrNoCertificatePort) {
		t.Fatal(err)
	}
	for _, n := range []uint8{4, 255} {
		if _, err := tls.NewClientManagement(context.Background(), tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: n}); !errors.Is(err, tls.ErrClientConfig) {
			t.Fatalf("MaxProvisioned %d: %v", n, err)
		}
	}
}

// TestProvisionRootRules holds chip's HandleProvisionRootCertificate
// (TLSCertificateManagementCluster.cpp:237-288 at 043d5633).
func TestProvisionRootRules(t *testing.T) {
	c, keys := newCerts(t, func(cfg *tls.CertificateManagementConfig) { cfg.MaxRootCertificates = 5 })
	ctx := peer(datatype.FabricIndex(testFabric))
	req := func(cert []byte, caid spec.Nullable[uint16]) tcmdef.ProvisionRootCertificateRequest {
		return tcmdef.ProvisionRootCertificateRequest{Certificate: cert, Caid: caid}
	}
	_, err := c.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate, req(make([]byte, 3001), spec.NullOf[uint16]()))
	wantStatus(t, "oversized", err, contract.StatusConstraintError)
	cert := testCertificate(t, 1)
	caid := provisionRoot(t, c, cert)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate, req(cert, spec.NullOf[uint16]()))
	wantStatus(t, "duplicate", err, contract.StatusAlreadyExists)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate, req(testCertificate(t, 2), spec.ValueOf[uint16](65535)))
	wantStatus(t, "CAID 65535", err, contract.StatusConstraintError)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate, req(testCertificate(t, 2), spec.ValueOf[uint16](77)))
	wantStatus(t, "unknown CAID", err, contract.StatusNotFound)
	bad := testCertificate(t, 3)
	keys.invalid[string(bad)] = true
	_, err = c.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate, req(bad, spec.NullOf[uint16]()))
	wantStatus(t, "invalid", err, contract.StatusDynamicConstraintError)
	// An update replaces the entry under its CAID.
	next := testCertificate(t, 4)
	resp, err := invoke[tcmdef.ProvisionRootCertificateResponse](ctx, t, c, tcmdef.CmdProvisionRootCertificate, req(next, spec.ValueOf(caid)))
	wantStatus(t, "update", err, contract.StatusSuccess)
	if got, _ := c.RootCertificate(datatype.FabricIndex(testFabric), caid); resp.Caid != caid || !bytes.Equal(*got.Certificate, next) {
		t.Fatalf("update: CAID %d", resp.Caid)
	}
	for i := int64(10); i < 14; i++ {
		provisionRoot(t, c, testCertificate(t, i))
	}
	_, err = c.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate, req(testCertificate(t, 20), spec.NullOf[uint16]()))
	wantStatus(t, "capacity", err, contract.StatusResourceExhausted)
	// The capacity is per fabric; the ids are the node's.
	resp, err = invoke[tcmdef.ProvisionRootCertificateResponse](peer(datatype.FabricIndex(otherFabric)), t, c, tcmdef.CmdProvisionRootCertificate, req(cert, spec.NullOf[uint16]()))
	wantStatus(t, "other fabric", err, contract.StatusSuccess)
	if resp.Caid != 5 {
		t.Fatalf("other fabric's CAID %d, want 5", resp.Caid)
	}
}

// TestLookupAndFindRules holds chip's lookups, finds and removals
// (TLSCertificateManagementCluster.cpp:291-382, :470-559 at 043d5633).
func TestLookupAndFindRules(t *testing.T) {
	c, _ := newCerts(t)
	ctx := peer(datatype.FabricIndex(testFabric))
	cert := testCertificate(t, 1)
	caid := provisionRoot(t, c, cert)
	sum := sha256.Sum256(cert)
	resp, err := invoke[tcmdef.LookupRootCertificateResponse](ctx, t, c, tcmdef.CmdLookupRootCertificate, tcmdef.LookupRootCertificateRequest{Fingerprint: sum[:]})
	wantStatus(t, "lookup", err, contract.StatusSuccess)
	if resp.Caid != caid {
		t.Fatalf("lookup CAID %d", resp.Caid)
	}
	_, err = c.MatterInvoke(ctx, tcmdef.CmdLookupRootCertificate, tcmdef.LookupRootCertificateRequest{Fingerprint: make([]byte, 65)})
	wantStatus(t, "long fingerprint", err, contract.StatusConstraintError)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdLookupRootCertificate, tcmdef.LookupRootCertificateRequest{Fingerprint: make([]byte, 32)})
	wantStatus(t, "unknown fingerprint", err, contract.StatusNotFound)
	_, err = c.MatterInvoke(peer(datatype.FabricIndex(otherFabric)), tcmdef.CmdLookupRootCertificate, tcmdef.LookupRootCertificateRequest{Fingerprint: sum[:]})
	wantStatus(t, "other fabric's lookup", err, contract.StatusNotFound)
	all, err := invoke[tcmdef.FindRootCertificateResponse](ctx, t, c, tcmdef.CmdFindRootCertificate, tcmdef.FindRootCertificateRequest{Caid: spec.NullOf[uint16]()})
	wantStatus(t, "find all", err, contract.StatusSuccess)
	if len(all.CertificateDetails) != 1 {
		t.Fatalf("find all %+v", all)
	}
	_, err = c.MatterInvoke(peer(datatype.FabricIndex(otherFabric)), tcmdef.CmdFindRootCertificate, tcmdef.FindRootCertificateRequest{Caid: spec.NullOf[uint16]()})
	wantStatus(t, "find none", err, contract.StatusNotFound)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdFindRootCertificate, tcmdef.FindRootCertificateRequest{Caid: spec.ValueOf[uint16](65535)})
	wantStatus(t, "find CAID 65535", err, contract.StatusConstraintError)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdRemoveRootCertificate, tcmdef.RemoveRootCertificateRequest{Caid: 65535})
	wantStatus(t, "remove CAID 65535", err, contract.StatusConstraintError)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdFindClientCertificate, tcmdef.FindClientCertificateRequest{Ccdid: spec.ValueOf[uint16](65535)})
	wantStatus(t, "find CCDID 65535", err, contract.StatusConstraintError)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdRemoveClientCertificate, tcmdef.RemoveClientCertificateRequest{Ccdid: 65535})
	wantStatus(t, "remove CCDID 65535", err, contract.StatusConstraintError)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdLookupClientCertificate, tcmdef.LookupClientCertificateRequest{Fingerprint: make([]byte, 65)})
	wantStatus(t, "client long fingerprint", err, contract.StatusConstraintError)
}

// TestClientCSRRules holds chip's HandleGenerateClientCsr
// (TLSCertificateManagementCluster.cpp:385-417 at 043d5633).
func TestClientCSRRules(t *testing.T) {
	c, keys := newCerts(t, func(cfg *tls.CertificateManagementConfig) { cfg.MaxClientCertificates = 5 })
	ctx := peer(datatype.FabricIndex(testFabric))
	_, err := c.MatterInvoke(ctx, tcmdef.CmdClientCsr, tcmdef.ClientCsrRequest{Nonce: make([]byte, 31), Ccdid: spec.NullOf[uint16]()})
	wantStatus(t, "short nonce", err, contract.StatusConstraintError)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdClientCsr, tcmdef.ClientCsrRequest{Nonce: make([]byte, 32), Ccdid: spec.ValueOf[uint16](9)}) // CertificateTableImpl.cpp:475
	wantStatus(t, "unknown CCDID", err, contract.StatusFailure)
	first := clientCSR(t, c).Ccdid
	// A CSR of an existing CCDID adds no entry.
	resp, err := invoke[tcmdef.ClientCsrResponse](ctx, t, c, tcmdef.CmdClientCsr, tcmdef.ClientCsrRequest{Nonce: make([]byte, 32), Ccdid: spec.ValueOf(first)})
	wantStatus(t, "renew", err, contract.StatusSuccess)
	if resp.Ccdid != first || len(readAs[[]tcmdef.TLSClientCertificateDetailStruct](t, specserver.LocalRead(c), tcmdef.AttrProvisionedClientCertificates)) != 1 {
		t.Fatalf("renew %+v", resp)
	}
	keys.csrErr = spec.Errorf(contract.StatusBusy, "busy")
	_, err = c.MatterInvoke(ctx, tcmdef.CmdClientCsr, tcmdef.ClientCsrRequest{Nonce: make([]byte, 32), Ccdid: spec.NullOf[uint16]()})
	wantStatus(t, "port status", err, contract.StatusBusy)
	keys.csrErr = errors.New("no key")
	_, err = c.MatterInvoke(ctx, tcmdef.CmdClientCsr, tcmdef.ClientCsrRequest{Nonce: make([]byte, 32), Ccdid: spec.NullOf[uint16]()})
	wantStatus(t, "port error", err, contract.StatusFailure)
	keys.csrErr = nil
	if next := clientCSR(t, c).Ccdid; next != first+1 {
		t.Fatalf("a failed CSR took an id: %d", next)
	}
	for range 3 {
		clientCSR(t, c)
	}
	_, err = c.MatterInvoke(ctx, tcmdef.CmdClientCsr, tcmdef.ClientCsrRequest{Nonce: make([]byte, 32), Ccdid: spec.NullOf[uint16]()})
	wantStatus(t, "capacity", err, contract.StatusResourceExhausted)
}

type mismatchedKeys struct{ *mockKeys }

func (mismatchedKeys) ClientKeyMatches(context.Context, datatype.FabricIndex, uint16, []byte) bool {
	return false
}

// TestProvisionClientRules holds chip's HandleProvisionClientCertificate
// (TLSCertificateManagementCluster.cpp:420-467 at 043d5633).
func TestProvisionClientRules(t *testing.T) {
	c, keys := newCerts(t)
	ctx := peer(datatype.FabricIndex(testFabric))
	ccdid := clientCSR(t, c).Ccdid
	req := func(cert []byte, inter [][]byte) tcmdef.ProvisionClientCertificateRequest {
		return tcmdef.ProvisionClientCertificateRequest{Ccdid: ccdid, ClientCertificate: cert, IntermediateCertificates: inter}
	}
	cases := []struct {
		name string
		req  tcmdef.ProvisionClientCertificateRequest
		want contract.Status
	}{
		{"CCDID 65535", tcmdef.ProvisionClientCertificateRequest{Ccdid: 65535, ClientCertificate: []byte{1}}, contract.StatusConstraintError},
		{"oversized", req(make([]byte, 3001), nil), contract.StatusConstraintError},
		{"eleven intermediates", req(testCertificate(t, 2), make([][]byte, 11)), contract.StatusConstraintError},
		{"oversized intermediate", req(testCertificate(t, 2), [][]byte{make([]byte, 3001)}), contract.StatusConstraintError},
		{"unknown CCDID", tcmdef.ProvisionClientCertificateRequest{Ccdid: 50, ClientCertificate: testCertificate(t, 3)}, contract.StatusNotFound},
	}
	for _, tc := range cases {
		_, err := c.MatterInvoke(ctx, tcmdef.CmdProvisionClientCertificate, tc.req)
		wantStatus(t, tc.name, err, tc.want)
	}
	bad := testCertificate(t, 4)
	keys.invalid[string(bad)] = true
	_, err := c.MatterInvoke(ctx, tcmdef.CmdProvisionClientCertificate, req(bad, nil))
	wantStatus(t, "invalid", err, contract.StatusDynamicConstraintError)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdProvisionClientCertificate, req(testCertificate(t, 5), [][]byte{bad}))
	wantStatus(t, "invalid intermediate", err, contract.StatusDynamicConstraintError)
	cert := testCertificate(t, 6)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdProvisionClientCertificate, req(cert, [][]byte{testCertificate(t, 7)}))
	wantStatus(t, "provision", err, contract.StatusSuccess)
	_, err = c.MatterInvoke(ctx, tcmdef.CmdProvisionClientCertificate, req(cert, nil))
	wantStatus(t, "duplicate", err, contract.StatusAlreadyExists)
	sum := sha256.Sum256(cert)
	resp, err := invoke[tcmdef.LookupClientCertificateResponse](ctx, t, c, tcmdef.CmdLookupClientCertificate, tcmdef.LookupClientCertificateRequest{Fingerprint: sum[:]})
	wantStatus(t, "lookup", err, contract.StatusSuccess)
	if resp.Ccdid != ccdid {
		t.Fatalf("lookup CCDID %d", resp.Ccdid)
	}
	m, err := tls.NewCertificateManagement(context.Background(), tls.CertificateManagementConfig{Version: versiontest.Profile(), MaxRootCertificates: 5, MaxClientCertificates: 5, Port: mismatchedKeys{keys}})
	if err != nil {
		t.Fatal(err)
	}
	id := clientCSR(t, m).Ccdid
	_, err = m.MatterInvoke(ctx, tcmdef.CmdProvisionClientCertificate, tcmdef.ProvisionClientCertificateRequest{Ccdid: id, ClientCertificate: testCertificate(t, 8)}) // CertificateTableImpl.cpp:526-529
	wantStatus(t, "key mismatch", err, contract.StatusDynamicConstraintError)
}

func TestDependencyAndFabricRemoval(t *testing.T) {
	m, certs, roots := newClient(t)
	ctx := peer(datatype.FabricIndex(testFabric))
	ccdid := clientCSR(t, certs).Ccdid
	req := provisionRequest(roots[0])
	req.Ccdid = spec.ValueOf(ccdid)
	provisionEndpoint(t, m, req)
	_, err := certs.MatterInvoke(ctx, tcmdef.CmdRemoveRootCertificate, tcmdef.RemoveRootCertificateRequest{Caid: roots[0]})
	wantStatus(t, "root in use", err, contract.StatusInvalidInState)
	_, err = certs.MatterInvoke(ctx, tcmdef.CmdRemoveClientCertificate, tcmdef.RemoveClientCertificateRequest{Ccdid: ccdid})
	wantStatus(t, "client in use", err, contract.StatusInvalidInState)
	_, err = certs.MatterInvoke(ctx, tcmdef.CmdRemoveRootCertificate, tcmdef.RemoveRootCertificateRequest{Caid: roots[1]})
	wantStatus(t, "root unused", err, contract.StatusSuccess)
	// Fabric isolation of the reads.
	if v, _ := m.MatterRead(peer(datatype.FabricIndex(otherFabric)), tcldef.AttrProvisionedEndpoints); len(v.(spec.List[tcldef.TLSEndpointStruct])) != 0 {
		t.Fatal("another fabric reads the endpoint")
	}
	if v, _ := certs.MatterRead(peer(datatype.FabricIndex(testFabric)), tcmdef.AttrProvisionedRootCertificates); len(v.(spec.List[tcmdef.TLSCertStruct])) != 1 {
		t.Fatal("the fabric's own read")
	}
	// The removal contract names the fabric each server holds state for.
	if got := m.MatterHeldFabrics(); len(got) != 1 || got[0] != datatype.FabricIndex(testFabric) {
		t.Fatalf("client held %v, want [%d]", got, testFabric)
	}
	if got := certs.MatterHeldFabrics(); len(got) != 1 || got[0] != datatype.FabricIndex(testFabric) {
		t.Fatalf("certificates held %v, want [%d]", got, testFabric)
	}
	if err := m.MatterDropFabric(context.Background(), datatype.FabricIndex(testFabric)); err != nil { // TLSClientManagementCluster.cpp:298-301
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if err := certs.MatterDropFabric(context.Background(), datatype.FabricIndex(testFabric)); err != nil { // TLSCertificateManagementCluster.cpp:583-587
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if len(m.MatterHeldFabrics()) != 0 || len(certs.MatterHeldFabrics()) != 0 {
		t.Fatal("a server still holds the removed fabric")
	}
	if len(readAs[[]tcldef.TLSEndpointStruct](t, specserver.LocalRead(m), tcldef.AttrProvisionedEndpoints)) != 0 ||
		len(readAs[[]tcmdef.TLSCertStruct](t, specserver.LocalRead(certs), tcmdef.AttrProvisionedRootCertificates)) != 0 ||
		len(readAs[[]tcmdef.TLSClientCertificateDetailStruct](t, specserver.LocalRead(certs), tcmdef.AttrProvisionedClientCertificates)) != 0 {
		t.Fatal("the fabric's entries survived its removal")
	}
}

// TestProvisionEndpointRules holds chip's HandleProvisionEndpoint
// (TLSClientManagementCluster.cpp:201-240 at 043d5633).
func TestProvisionEndpointRules(t *testing.T) {
	m, _, roots := newClient(t)
	ctx := peer(datatype.FabricIndex(testFabric))
	id := provisionEndpoint(t, m, provisionRequest(roots[0]))
	_, err := m.MatterInvoke(ctx, tcldef.CmdProvisionEndpoint, provisionRequest(roots[1]))
	if code, ok := clusterCode(err); !ok || code != uint8(tcldef.StatusCodeEndpointAlreadyInstalled) {
		t.Fatalf("same host and port: %v", err)
	}
	long := provisionRequest(roots[0])
	long.Hostname = make([]byte, 254)
	_, err = m.MatterInvoke(ctx, tcldef.CmdProvisionEndpoint, long)
	wantStatus(t, "long hostname", err, contract.StatusConstraintError)
	big := provisionRequest(65535)
	_, err = m.MatterInvoke(ctx, tcldef.CmdProvisionEndpoint, big)
	wantStatus(t, "CAID 65535", err, contract.StatusConstraintError)
	upd := provisionRequest(roots[1])
	upd.Port = 8443
	upd.EndpointId = spec.ValueOf[uint16](42)
	_, err = m.MatterInvoke(ctx, tcldef.CmdProvisionEndpoint, upd)
	wantStatus(t, "unknown endpoint", err, contract.StatusNotFound)
	if err := m.MutateEndpointReferenceCount(context.Background(), "cam", datatype.FabricIndex(testFabric), id, 2); err != nil {
		t.Fatal(err)
	}
	_, err = m.MatterInvoke(ctx, tcldef.CmdRemoveEndpoint, tcldef.RemoveEndpointRequest{EndpointId: id}) // Core §14.5.7.5
	wantStatus(t, "in use", err, contract.StatusInvalidInState)
	// An update keeps the id and the count, so the endpoint stays in use
	// (tls-client-management-instance.cpp:310-325 at 043d5633).
	upd.EndpointId = spec.ValueOf(id)
	resp, err := invoke[tcldef.ProvisionEndpointResponse](ctx, t, m, tcldef.CmdProvisionEndpoint, upd)
	wantStatus(t, "update", err, contract.StatusSuccess)
	if e, _ := m.ProvisionedEndpoint(datatype.FabricIndex(testFabric), id); resp.EndpointId != id || e.ReferenceCount != 2 || e.Port != 8443 {
		t.Fatalf("update %+v", e)
	}
	_, err = m.MatterInvoke(ctx, tcldef.CmdRemoveEndpoint, tcldef.RemoveEndpointRequest{EndpointId: id})
	wantStatus(t, "in use after the update", err, contract.StatusInvalidInState)
	if err := m.MutateEndpointReferenceCount(context.Background(), "cam", datatype.FabricIndex(testFabric), id, -5); err != nil { // the count stops at 0
		t.Fatal(err)
	}
	if err := m.MutateEndpointReferenceCount(context.Background(), "cam", datatype.FabricIndex(testFabric), id, 127); err != nil {
		t.Fatal(err)
	}
	if err := m.MutateEndpointReferenceCount(context.Background(), "cam", datatype.FabricIndex(testFabric), id, 127); err != nil {
		t.Fatal(err)
	}
	if err := m.MutateEndpointReferenceCount(context.Background(), "cam", datatype.FabricIndex(testFabric), id, 2); !errors.Is(err, tls.ErrReferenceCount) { // a count above 255
		t.Fatal(err)
	}
	if err := m.MutateEndpointReferenceCount(context.Background(), "cam", datatype.FabricIndex(testFabric), 99, 1); !errors.Is(err, tls.ErrNoEndpoint) {
		t.Fatal(err)
	}
	for i := range 9 {
		r := provisionRequest(roots[0])
		r.Port = uint16(1000 + i)
		provisionEndpoint(t, m, r)
	}
	r := provisionRequest(roots[0])
	r.Port = 2000
	_, err = m.MatterInvoke(ctx, tcldef.CmdProvisionEndpoint, r)
	wantStatus(t, "capacity", err, contract.StatusResourceExhausted)
}

func TestNoCertificatesLookup(t *testing.T) {
	m, err := tls.NewClientManagement(context.Background(), tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: 5})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.MatterInvoke(peer(datatype.FabricIndex(testFabric)), tcldef.CmdProvisionEndpoint, provisionRequest(0))
	if code, ok := clusterCode(err); !ok || code != uint8(tcldef.StatusCodeRootCertificateNotFound) {
		t.Fatalf("without certificates: %v", err)
	}
}

func TestPersistence(t *testing.T) {
	st := &mapStore{}
	keys := &mockKeys{invalid: map[string]bool{}}
	ccfg := tls.CertificateManagementConfig{Version: versiontest.Profile(), MaxRootCertificates: 5, MaxClientCertificates: 5, Port: keys, Store: st, Key: "root"}
	c, err := tls.NewCertificateManagement(context.Background(), ccfg)
	if err != nil {
		t.Fatal(err)
	}
	caid := provisionRoot(t, c, testCertificate(t, 1))
	m, err := tls.NewClientManagement(context.Background(), tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: 5, Certificates: c, Store: st, Key: "root"})
	if err != nil {
		t.Fatal(err)
	}
	id := provisionEndpoint(t, m, provisionRequest(caid))
	if err := m.MutateEndpointReferenceCount(context.Background(), "cam", datatype.FabricIndex(testFabric), id, 3); err != nil {
		t.Fatal(err)
	}
	c2, err := tls.NewCertificateManagement(context.Background(), ccfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c2.RootCertificate(datatype.FabricIndex(testFabric), caid); !ok {
		t.Fatal("the root certificate was not restored")
	}
	if next := provisionRoot(t, c2, testCertificate(t, 2)); next != caid+1 {
		t.Fatalf("the restored allocator gave %d", next)
	}
	m2, err := tls.NewClientManagement(context.Background(), tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: 5, Certificates: c2, Store: st, Key: "root"})
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := m2.ProvisionedEndpoint(datatype.FabricIndex(testFabric), id); !ok || e.ReferenceCount != 3 {
		t.Fatalf("the restored endpoint %+v, %v: want it in use as it was saved", e, ok)
	}
	// A failed save keeps the table as it was and answers FAILURE.
	st.failSet = true
	_, err = c2.MatterInvoke(peer(datatype.FabricIndex(testFabric)), tcmdef.CmdProvisionRootCertificate,
		tcmdef.ProvisionRootCertificateRequest{Certificate: testCertificate(t, 3), Caid: spec.NullOf[uint16]()})
	wantStatus(t, "failed save", err, contract.StatusFailure)
	if n := len(readAs[[]tcmdef.TLSCertStruct](t, specserver.LocalRead(c2), tcmdef.AttrProvisionedRootCertificates)); n != 2 {
		t.Fatalf("%d root certificates after a failed save", n)
	}
	st.m["tls.certificates:broken"] = "{"
	if _, err := tls.NewCertificateManagement(context.Background(), tls.CertificateManagementConfig{Version: versiontest.Profile(), MaxRootCertificates: 5, MaxClientCertificates: 5, Port: keys, Store: st, Key: "broken"}); !errors.Is(err, tls.ErrStore) {
		t.Fatal(err)
	}
}

func TestHostInterfaces(t *testing.T) {
	m, certs, _ := newClient(t)
	var _ tcmdef.Host = certs
	var _ tcldef.Host = m
	if err := certs.SetDependencyChecker(nil); !errors.Is(err, tls.ErrDependencyChecker) {
		t.Fatalf("SetDependencyChecker(nil) = %v, want ErrDependencyChecker", err)
	}
	if _, ok := certs.ClientCertificate(datatype.FabricIndex(testFabric), 3); ok {
		t.Fatal("unknown client certificate found")
	}
}

// hostLookup is a host's own CertificateLookup: it records the checker
// the ClientManagement installs.
type hostLookup struct {
	checker tcmdef.DependencyChecker
	refuse  error
}

func (*hostLookup) RootCertificate(datatype.FabricIndex, uint16) (tcmdef.TLSCertStruct, bool) {
	return tcmdef.TLSCertStruct{}, false
}

func (*hostLookup) ClientCertificate(datatype.FabricIndex, uint16) (tcmdef.TLSClientCertificateDetailStruct, bool) {
	return tcmdef.TLSClientCertificateDetailStruct{}, false
}

func (h *hostLookup) SetDependencyChecker(checker tcmdef.DependencyChecker) error {
	if h.refuse != nil {
		return h.refuse
	}
	h.checker = checker
	return nil
}

// TestClientManagementInstallsItsChecker: every CertificateLookup takes
// the ClientManagement built on it as its dependency checker, a host's
// own included, and a refusal — a CertificateManagement configured with
// another Checker among them — fails the construction instead of leaving
// the certificates unguarded.
func TestClientManagementInstallsItsChecker(t *testing.T) {
	host := &hostLookup{}
	m, err := tls.NewClientManagement(context.Background(), tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: 5, Certificates: host})
	if err != nil {
		t.Fatal(err)
	}
	if host.checker != tcmdef.DependencyChecker(m) {
		t.Fatalf("the host's lookup holds checker %v, want the ClientManagement", host.checker)
	}
	refused := errors.New("refused")
	if _, err := tls.NewClientManagement(context.Background(), tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: 5, Certificates: &hostLookup{refuse: refused}}); !errors.Is(err, refused) || !errors.Is(err, tls.ErrClientConfig) {
		t.Fatalf("refusing lookup: %v, want ErrClientConfig wrapping the refusal", err)
	}
	other, _, _ := newClient(t)
	c, _ := newCerts(t, func(cfg *tls.CertificateManagementConfig) { cfg.Checker = other })
	if _, err := tls.NewClientManagement(context.Background(), tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: 5, Certificates: c}); !errors.Is(err, tls.ErrDependencyChecker) {
		t.Fatalf("over a configured Checker: %v, want ErrDependencyChecker", err)
	}
}

// TestEndpointSharesAreKeptByHolder: a restarted server refuses to remove an
// endpoint before its holder is back; the holder then replaces its own share
// and leaves the others'; a refused save and a count past 255 change nothing.
func TestEndpointSharesAreKeptByHolder(t *testing.T) {
	ctx, fabric := context.Background(), datatype.FabricIndex(testFabric)
	st := &mapStore{}
	certs, err := tls.NewCertificateManagement(ctx, tls.CertificateManagementConfig{Version: versiontest.Profile(), MaxRootCertificates: 5, MaxClientCertificates: 5, Port: &mockKeys{invalid: map[string]bool{}}, Store: st, Key: "root"})
	if err != nil {
		t.Fatal(err)
	}
	caid := provisionRoot(t, certs, testCertificate(t, 1))
	open := func() *tls.ClientManagement {
		t.Helper()
		m, err := tls.NewClientManagement(ctx, tls.ClientManagementConfig{Version: versiontest.Profile(), MaxProvisioned: 5, Certificates: lookupOnly{certs}, Store: st, Key: "root"})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := open()
	id := provisionEndpoint(t, m, provisionRequest(caid))
	count := func(m *tls.ClientManagement) uint8 {
		t.Helper()
		e, ok := m.ProvisionedEndpoint(fabric, id)
		if !ok {
			t.Fatal("the endpoint is gone")
		}
		return e.ReferenceCount
	}
	hold := func(m *tls.ClientManagement, holder string, n uint8) error {
		return m.HoldEndpoints(ctx, holder, []tcldef.EndpointUse{{FabricIndex: fabric, EndpointID: id, Count: n}, {FabricIndex: fabric, EndpointID: id + 1, Count: 1}})
	}
	if err := errors.Join(hold(m, "one", 2), hold(m, "two", 3)); err != nil || count(m) != 5 {
		t.Fatalf("two holders: %v, count %d", err, count(m))
	}
	m = open()
	_, err = m.MatterInvoke(peer(fabric), tcldef.CmdRemoveEndpoint, tcldef.RemoveEndpointRequest{EndpointId: id})
	wantStatus(t, "RemoveEndpoint after a restart", err, contract.StatusInvalidInState)
	if err := hold(m, "one", 1); err != nil || count(m) != 4 {
		t.Errorf("one is back with one use: %v, count %d", err, count(m))
	}
	if err := m.MutateEndpointReferenceCount(ctx, "one", fabric, id, -5); err != nil || count(m) != 3 {
		t.Errorf("one takes more than it has: %v, count %d; want two's share", err, count(m))
	}
	if err := hold(m, "one", 253); !errors.Is(err, tls.ErrReferenceCount) || count(m) != 3 {
		t.Errorf("past 255: %v, count %d", err, count(m))
	}
	st.failSet = true
	if err := m.HoldEndpoints(ctx, "two", nil); err == nil || count(m) != 3 {
		t.Errorf("a refused save: %v, count %d", err, count(m))
	}
	if err := hold(m, "two", 3); err != nil {
		t.Errorf("an unchanged share was saved: %v", err)
	}
	st.failSet = false
	if err := m.HoldEndpoints(ctx, "two", nil); err != nil {
		t.Fatal(err)
	}
	_, err = m.MatterInvoke(peer(fabric), tcldef.CmdRemoveEndpoint, tcldef.RemoveEndpointRequest{EndpointId: id})
	wantStatus(t, "RemoveEndpoint once nobody holds it", err, contract.StatusSuccess)
}

// lookupOnly takes the checker of every server built on it.
type lookupOnly struct{ *tls.CertificateManagement }

func (lookupOnly) SetDependencyChecker(tcmdef.DependencyChecker) error { return nil }
