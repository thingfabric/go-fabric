// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tls_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	tcldef "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestChangesFormAChain: the lists the commands of a fabric change are told in the
// order they were stored, whichever command was the first to answer. A command the
// other goroutine was ahead of is refused and changes nothing.
func TestChangesFormAChain(t *testing.T) {
	t.Parallel()
	certs, _ := newCerts(t)
	roots := [][]byte{testCertificate(t, 1), testCertificate(t, 2), testCertificate(t, 3)}
	ctx := peer(datatype.FabricIndex(testFabric))
	paritytest.ChangesFormAChain(t, "tls.CertificateManagement", certs, 50, func(i int) {
		resp, err := certs.MatterInvoke(ctx, tcmdef.CmdProvisionRootCertificate, tcmdef.ProvisionRootCertificateRequest{Certificate: roots[i%3], Caid: spec.NullOf[uint16]()})
		if err != nil {
			return
		}
		_, _ = certs.MatterInvoke(ctx, tcmdef.CmdRemoveRootCertificate, tcmdef.RemoveRootCertificateRequest{Caid: resp.(tcmdef.ProvisionRootCertificateResponse).Caid})
	})
	client, _, caids := newClient(t)
	paritytest.ChangesFormAChain(t, "tls.ClientManagement", client, 50, func(i int) {
		req := provisionRequest(caids[i%2])
		req.Port = uint16(i%9 + 1)
		resp, err := client.MatterInvoke(ctx, tcldef.CmdProvisionEndpoint, req)
		if err != nil {
			return
		}
		_, _ = client.MatterInvoke(ctx, tcldef.CmdRemoveEndpoint, tcldef.RemoveEndpointRequest{EndpointId: resp.(tcldef.ProvisionEndpointResponse).EndpointId})
	})
}
