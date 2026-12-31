// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"bytes"
	"context"
	"encoding/hex"
	"log/slog"
	"strings"
	"testing"

	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	netcomm "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/im"
)

// TestDeviceTextHoldsNoCredential: a device that repeats the credential it was
// sent in its DebugText gets it into neither the error a step returns, nor the
// step's data, nor the log; the rest of its text stays. The credential is
// taken out before the text is cut, so none of its characters is left at the
// cut.
func TestDeviceTextHoldsNoCredential(t *testing.T) {
	t.Parallel()
	const passphrase = "correct horse battery"
	key := bytes.Repeat([]byte{0xAB, 0xCD}, 8)
	dataset := append([]byte{0x05, 16}, key...)
	wifi := func(o *Options) { o.WiFiNetwork = &WiFiNetwork{SSID: "lab", Credentials: passphrase} }
	thread := func(o *Options) { o.ThreadNetwork = &ThreadNetwork{OperationalDataset: dataset, NetworkName: "mesh"} }
	configureWiFi, configureThread := (*flow).configureNetworkWifi, (*flow).configureNetworkThread
	refused := netcomm.NetworkCommissioningStatusAuthFailure
	for _, c := range []struct {
		name      string
		opts      func(*Options)
		feature   netcomm.Feature
		configure func(*flow, context.Context) (stepResult, error)
		secret    string
		text      string // around the secret
		add       bool   // the add is refused, else the connect
	}{
		{"Wi-Fi add", wifi, netcomm.FeatureWiFiNetworkInterface, configureWiFi, passphrase, "bad key ", true},
		{"Wi-Fi connect", wifi, netcomm.FeatureWiFiNetworkInterface, configureWiFi, passphrase, "bad key ", false},
		{"Wi-Fi add at the cut", wifi, netcomm.FeatureWiFiNetworkInterface, configureWiFi, passphrase, strings.Repeat("x", maxDeviceText-10), true},
		{"Thread add, the dataset", thread, netcomm.FeatureThreadNetworkInterface, configureThread, hex.EncodeToString(dataset), "bad dataset ", true},
		{"Thread connect, the key", thread, netcomm.FeatureThreadNetworkInterface, configureThread, strings.ToUpper(hex.EncodeToString(key)), "bad key ", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := &netDevice{debug: c.text + c.secret}
			if c.add {
				d.addStatus = refused
			} else {
				d.connect = refused
			}
			f := netFlow(t, d, c.feature, c.opts)
			var log bytes.Buffer
			f.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
			_, err := c.configure(f, context.Background())
			if err == nil {
				t.Fatal("the refusal is no error")
			}
			data := f.takeData()
			for where, text := range map[string]string{"error": err.Error(), "step data": data.NetworkDebugText, "log": log.String()} {
				if strings.Contains(text, c.secret[:8]) {
					t.Errorf("%s holds the credential: %q", where, text)
				}
			}
			if !strings.Contains(err.Error(), c.text) || !strings.HasPrefix(data.NetworkDebugText, c.text) {
				t.Errorf("the device's own words are gone: %q, %q", err, data.NetworkDebugText)
			}
		})
	}
}

// TestLaterDeviceTextHoldsNoCredential: an answer to a later command is
// cleaned too, one that states no more than its field may hold included.
func TestLaterDeviceTextHoldsNoCredential(t *testing.T) {
	t.Parallel()
	const passphrase = "eight888"
	f, _ := newTestFlow(t, func(req imRequest) (uint8, []byte, bool) {
		path, _, err := decodeInvoke(req.payload)
		if err != nil {
			return 0, nil, false
		}
		path.Command = gencomm.CmdSetRegulatoryConfigResponse
		return im.OpcodeInvokeResponse, invokeResponseOf(path, gencomm.SetRegulatoryConfigResponse{
			ErrorCode: gencomm.CommissioningErrorBusyWithOtherAdmin, DebugText: strings.Repeat(passphrase, 16),
		}), true
	})
	f.opts.WiFiNetwork = &WiFiNetwork{SSID: "lab", Credentials: passphrase}
	res, err := f.invoke(context.Background(), gencomm.SetRegulatoryConfigRequest{CountryCode: "XX"}, false)
	if err != nil {
		t.Fatal(err)
	}
	var resp gencomm.SetRegulatoryConfigResponse
	if err := response(res, "SetRegulatoryConfigResponse", resp.DecodeTLV); err != nil {
		t.Fatal(err)
	}
	if resp.DebugText == "" || strings.Contains(resp.DebugText, passphrase) {
		t.Errorf("DebugText = %q", resp.DebugText)
	}
}
