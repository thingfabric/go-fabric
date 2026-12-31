// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netinfra_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/netinfra"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestChangesFormAChain: the credentials' two attributes are told in the order they
// were stored, with the passphrase's count and the way to null and back.
func TestChangesFormAChain(t *testing.T) {
	t.Parallel()
	srv, err := netinfra.NewWiFiManagement(netinfra.WiFiManagementConfig{Version: versiontest.Profile()})
	mustT(t, err)
	paritytest.ChangesFormAChain(t, "netinfra.WiFiManagementServer", srv, 100, func(i int) {
		if i%5 == 4 {
			mustT(t, srv.ClearNetworkCredentials(t.Context()))
			return
		}
		mustT(t, srv.SetNetworkCredentials(t.Context(), []byte{'a' + byte(i%7)}, []byte{'p', 'a', 's', 's', 'w', 'o', 'r', 'd', '0' + byte(i%10)}))
	})
}
