// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package netinfra_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/netinfra"
	tdir "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	wdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/tlv"
)

// octets is a bare octet-string attribute value for a write.
type octets []byte

func (o octets) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) { enc.PutOctets(tag, o) }

// TestNetinfraOverTheWire runs both servers on a commissioned pair: the
// bridge stamps the CASE session the passphrase and the dataset need
// (dispatchInvokeRequest, bridge/receive_dispatch.go), the timed AddNetwork
// stores a network, the controller's write of PreferredExtendedPanID passes
// chip's rule, and an untimed AddNetwork is refused by the definition's
// timed requirement.
func TestNetinfraOverTheWire(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	wifi, err := netinfra.NewWiFiManagement(netinfra.WiFiManagementConfig{Version: versiontest.Profile(), Clock: site.Clock()})
	mustT(t, err)
	mustT(t, wifi.SetNetworkCredentials(context.Background(), testSSID, testPassphrase))
	dir, err := netinfra.NewThreadDirectory(ctx, netinfra.ThreadDirectoryConfig{Version: versiontest.Profile()})
	mustT(t, err)
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{fabrictest.Endpoint("nim", 0x0090, wifi, dir)},
	}})
	ep, ok := pair.Device.EndpointOf("nim")
	if !ok {
		t.Fatal("no nim endpoint")
	}

	res, err := fabrictest.Invoke(ctx, pair, ep, wdef.NetworkPassphraseRequestRequest{})
	mustT(t, err)
	var pass wdef.NetworkPassphraseResponse
	mustT(t, pass.DecodeTLV(res.Fields))
	if !bytes.Equal(pass.Passphrase, testPassphrase) {
		t.Error("NetworkPassphraseResponse does not carry the passphrase")
	}

	_, err = fabrictest.InvokeUntimed(ctx, pair, ep, tdir.AddNetworkRequest{OperationalDataset: dataset1})
	var se *client.StatusError
	if !errors.As(err, &se) || se.Status != contract.StatusNeedsTimedInteraction {
		t.Errorf("untimed AddNetwork: %v, want NEEDS_TIMED_INTERACTION", err)
	}
	_, err = fabrictest.InvokeTimed(ctx, pair, ep, tdir.AddNetworkRequest{OperationalDataset: dataset1})
	mustT(t, err)

	pref := client.AttributeAt(ep, tdir.ClusterID, tdir.AttrPreferredExtendedPanId)
	mustT(t, fabrictest.Write(ctx, pair, pref, octets(exPanID1)))
	err = fabrictest.Write(ctx, pair, pref, octets(exPanID2))
	if !errors.As(err, &se) || se.Status != contract.StatusConstraintError {
		t.Errorf("write of an unknown network: %v, want CONSTRAINT_ERROR", err)
	}

	res, err = fabrictest.Invoke(ctx, pair, ep, tdir.GetOperationalDatasetRequest{ExtendedPanId: exPanID1})
	mustT(t, err)
	var ds tdir.OperationalDatasetResponse
	mustT(t, ds.DecodeTLV(res.Fields))
	if !bytes.Equal(ds.OperationalDataset, dataset1) {
		t.Error("OperationalDatasetResponse does not carry the stored dataset")
	}
}
