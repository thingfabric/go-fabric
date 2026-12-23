// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package tls_test

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	"thingfabric.dev/go-fabric/cluster/tls"
)

// peerOver is a peer of fabric whose session carries Large Messages or not.
func peerOver(fabric datatype.FabricIndex, largeMessage bool) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{
		AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: datatype.NodeID(testPeerNode), LargeMessage: largeMessage,
	})
}

// provisionedCerts is a server with one root and one client certificate
// (with an intermediate) on the test fabric, and a CSR-only client entry.
func provisionedCerts(t *testing.T) (c *tls.CertificateManagement, root, client, inter []byte) {
	t.Helper()
	c, _ = newCerts(t)
	root, client, inter = testCertificate(t, 1), testCertificate(t, 2), testCertificate(t, 3)
	provisionRoot(t, c, root)
	ccdid := clientCSR(t, c).Ccdid
	_, err := c.MatterInvoke(peer(datatype.FabricIndex(testFabric)), tcmdef.CmdProvisionClientCertificate,
		tcmdef.ProvisionClientCertificateRequest{Ccdid: ccdid, ClientCertificate: client, IntermediateCertificates: [][]byte{inter}})
	wantStatus(t, "ProvisionClientCertificate", err, contract.StatusSuccess)
	clientCSR(t, c) // a CSR-only entry: ClientCertificate NULL
	return c, root, client, inter
}

// TestProvisionedCertificatesOverNonLargeMessageTransport: a peer reading
// ProvisionedRootCertificates or ProvisionedClientCertificates over a
// session without Large Messages sees each entry's id and fabric alone —
// Certificate, ClientCertificate and IntermediateCertificates omitted, a
// NULL ClientCertificate too (Core §14.4.4.3, §14.4.4.4, §14.4.5.2,
// §14.4.5.4; TC_TLSCERT_2_2.py:126-132, TC_TLSCERT_2_9.py:174-181 at
// 043d5633; ADR 0037).
func TestProvisionedCertificatesOverNonLargeMessageTransport(t *testing.T) {
	c, _, _, _ := provisionedCerts(t)
	ctx := peerOver(datatype.FabricIndex(testFabric), false)
	roots := readAs[[]tcmdef.TLSCertStruct](t, func(id datatype.AttributeID) (any, bool) { return c.MatterRead(ctx, id) }, tcmdef.AttrProvisionedRootCertificates)
	if len(roots) != 1 || roots[0].Caid != 0 || roots[0].FabricIndex != datatype.FabricIndex(testFabric) || roots[0].Certificate != nil {
		t.Fatalf("ProvisionedRootCertificates %+v, want the id alone", roots)
	}
	clients := readAs[[]tcmdef.TLSClientCertificateDetailStruct](t, func(id datatype.AttributeID) (any, bool) { return c.MatterRead(ctx, id) }, tcmdef.AttrProvisionedClientCertificates)
	if len(clients) != 2 {
		t.Fatalf("ProvisionedClientCertificates %+v, want two entries", clients)
	}
	for _, e := range clients {
		if e.FabricIndex != datatype.FabricIndex(testFabric) || e.ClientCertificate != nil || e.IntermediateCertificates != nil {
			t.Errorf("client entry %+v, want the id alone", e)
		}
	}
}

// TestProvisionedCertificatesOverLargeMessageTransport: over a session
// that carries Large Messages the entries are read in full.
func TestProvisionedCertificatesOverLargeMessageTransport(t *testing.T) {
	c, root, client, inter := provisionedCerts(t)
	ctx := peerOver(datatype.FabricIndex(testFabric), true)
	roots := readAs[[]tcmdef.TLSCertStruct](t, func(id datatype.AttributeID) (any, bool) { return c.MatterRead(ctx, id) }, tcmdef.AttrProvisionedRootCertificates)
	if len(roots) != 1 || roots[0].Certificate == nil || !bytes.Equal(*roots[0].Certificate, root) {
		t.Fatalf("ProvisionedRootCertificates %+v, want the certificate", roots)
	}
	clients := readAs[[]tcmdef.TLSClientCertificateDetailStruct](t, func(id datatype.AttributeID) (any, bool) { return c.MatterRead(ctx, id) }, tcmdef.AttrProvisionedClientCertificates)
	if len(clients) != 2 {
		t.Fatalf("ProvisionedClientCertificates %+v, want two entries", clients)
	}
	full, pending := clients[0], clients[1]
	if full.ClientCertificate == nil || full.ClientCertificate.Null || !bytes.Equal(full.ClientCertificate.Value, client) ||
		full.IntermediateCertificates == nil || len(*full.IntermediateCertificates) != 1 || !bytes.Equal((*full.IntermediateCertificates)[0], inter) {
		t.Errorf("provisioned entry %+v, want certificate and intermediate", full)
	}
	if pending.ClientCertificate == nil || !pending.ClientCertificate.Null || pending.IntermediateCertificates == nil || len(*pending.IntermediateCertificates) != 0 {
		t.Errorf("CSR-only entry %+v, want a NULL certificate and an empty list", pending)
	}
}
