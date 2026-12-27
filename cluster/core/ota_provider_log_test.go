// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/logattrs"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// TestOTAProviderCommandsAreLogged: each command of a requestor and its answer
// name the same session, exchange and message, and the update token's
// fingerprint pairs the offer with the apply and the notification. Neither the
// token nor the metadata is in any line, in any notation a handler would use.
func TestOTAProviderCommandsAreLogged(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	const secret = "marker-metadata"
	f := newOTAFixture(t, func(c *OTAProviderConfig) {
		c.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	f.src.img.MetadataForRequestor = []byte(secret)
	invoke := func(exchange datatype.ExchangeID, message datatype.MessageCounter, cmd datatype.CommandID, req any) (any, string) {
		t.Helper()
		ctx := logattrs.WithRequest(otaCtx(7), logattrs.Request{
			Exchange:  logattrs.Exchange{FabricIndex: otaTestPeer.FabricIndex, NodeID: otaTestPeer.NodeID, SessionID: 7, ExchangeID: exchange},
			MessageID: &message,
		})
		resp, err := f.p.MatterInvoke(ctx, cmd, req)
		if err != nil {
			t.Fatal(err)
		}
		return resp, fmt.Sprintf(" fabric_index=%d node_id=%d session_id=7 exchange_id=%d message_id=%d ", otaTestPeer.FabricIndex, uint64(otaTestPeer.NodeID), exchange, message)
	}
	query := bdxQuery()
	hardware, location, consent, metadata := uint16(3), "DE", true, []byte(secret)
	query.HardwareVersion, query.Location, query.RequestorCanConsent, query.MetadataForProvider = &hardware, &location, &consent, &metadata
	resp, queried := invoke(11, 101, provdef.CmdQueryImage, query)
	offer := resp.(provdef.QueryImageResponse)
	if offer.UpdateToken == nil || offer.ImageUri == nil {
		t.Fatalf("no offer: %+v", offer)
	}
	token := *offer.UpdateToken
	_, applied := invoke(12, 102, provdef.CmdApplyUpdateRequest, provdef.ApplyUpdateRequestRequest{UpdateToken: token, NewVersion: *offer.SoftwareVersion})
	_, notified := invoke(13, 103, provdef.CmdNotifyUpdateApplied, provdef.NotifyUpdateAppliedRequest{UpdateToken: token, SoftwareVersion: *offer.SoftwareVersion})

	tokenAttrs := fmt.Sprintf("token_id=%s token_bytes=%d", pairsignal.TokenID(token), len(token))
	for _, want := range []string{
		"msg=ota.provider.query_image" + queried + "vendor_id=65521 product_id=32769 sw_version=1 protocols=[0] hw_version=3 location=DE can_consent=true metadata_bytes=15\n",
		"msg=ota.provider.query_image_response" + queried + fmt.Sprintf("status=0 image_uri=%s sw_version=%d sw_version_string=", *offer.ImageUri, *offer.SoftwareVersion),
		tokenAttrs + " metadata_bytes=15\n",
		"msg=ota.provider.apply_update_request" + applied + tokenAttrs + fmt.Sprintf(" sw_version=%d\n", *offer.SoftwareVersion),
		"msg=ota.provider.apply_update_response" + applied + "action=0 delay=0s\n",
		"msg=ota.provider.notify_update_applied" + notified + tokenAttrs + fmt.Sprintf(" sw_version=%d\n", *offer.SoftwareVersion),
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("no %q in\n%s", want, log.String())
		}
	}
	for _, s := range [][]byte{token, []byte(secret)} {
		for _, form := range []string{string(s), hex.EncodeToString(s), base64.StdEncoding.EncodeToString(s), fmt.Sprintf("%d", s), strconv.Quote(string(s))} {
			if strings.Contains(strings.ToLower(log.String()), strings.ToLower(form)) {
				t.Errorf("a secret is in the log as %q", form)
			}
		}
	}

	// A call without a message of a peer names the requestor alone.
	log.Reset()
	f.query(t, 7, bdxQuery())
	if want := fmt.Sprintf("msg=ota.provider.query_image fabric_index=%d node_id=%d vendor_id=", otaTestPeer.FabricIndex, uint64(otaTestPeer.NodeID)); !strings.Contains(log.String(), want) {
		t.Errorf("no %q in\n%s", want, log.String())
	}
	log.Reset()
	f.p.logger = slog.New(slog.NewTextHandler(&log, nil))
	f.p.logQuery(context.Background(), otaTestPeer, bdxQuery())
	if log.Len() != 0 {
		t.Errorf("a line at info: %q", log.String())
	}
}

// TestOTAProviderLogsNoCredentialOfAnImageURI: an HTTPS URI a host offers is
// stated without its user info, query and fragment, a BDX URI whole.
func TestOTAProviderLogsNoCredentialOfAnImageURI(t *testing.T) {
	t.Parallel()
	const marker = "marker-credential"
	for uri, want := range map[string]string{
		"https://" + marker + ":" + marker + "@ota.example:8443/a%2Fb/fw.ota?token=" + marker + "#" + marker: "https://ota.example:8443/a%2Fb/fw.ota",
		"https://ota.example/fw.ota?":            "https://ota.example/fw.ota",
		"https:" + marker + "@ota.example/fw":    "(not stated)",
		"https://ota.example/%zz?key=" + marker:  "(not stated)",
		"bdx://00000000000000AB/fw.ota?part=1#2": "bdx://00000000000000AB/fw.ota?part=1#2",
	} {
		var log bytes.Buffer
		p := &OTAProvider{logger: slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))}
		p.logQueryAnswer(context.Background(), otaTestPeer, provdef.QueryImageResponse{ImageUri: &uri})
		if !strings.Contains(log.String(), `"image_uri":"`+want+`"`) {
			t.Errorf("%s: want image_uri %q in %s", uri, want, log.String())
		}
		if strings.Contains(log.String(), marker) {
			t.Errorf("%s: the credential is in %s", uri, log.String())
		}
	}
}
