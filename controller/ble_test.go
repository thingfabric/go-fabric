// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// wifiDriver is a Wi-Fi driver that joins every network it is given.
type wifiDriver struct {
	mu       sync.Mutex
	connects []string
}

func (w *wifiDriver) ScanNetworks(_ context.Context, ssid []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	return 0, "", []contract.WiFiScanResult{{SSID: bytes.Clone(ssid), BSSID: make([]byte, 6), Channel: 6}}
}

func (w *wifiDriver) ConnectNetwork(_ context.Context, ssid, credentials []byte) (status uint8, debugText string, errorValue int32) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.connects = append(w.connects, string(ssid)+"/"+string(credentials))
	return 0, "", 0
}

// TestPairOverBLE: PairOptions.BLE finds the site's Wi-Fi device by its
// BLE advertisement (an in-memory central, bletest), runs PASE over BTP,
// provisions PairOptions.WiFi through the network steps, and completes over
// CASE on the site's network.
func TestPairOverBLE(t *testing.T) {
	t.Parallel()
	drv := &wifiDriver{}
	site, dev, c := siteController(t, fabrictest.Topology{BLE: true, Configure: func(cfg *node.Config) {
		cfg.Network.WiFi = &node.WiFi{Driver: drv}
	}}, nil)
	p := dev.BLE()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{BLE: bletest.NewCentral(p)}); !errors.Is(err, controller.ErrConfiguration) {
		t.Fatalf("BLE without a network: %v, want ErrConfiguration", err)
	}
	if err := site.Run(ctx, func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{
			BLE: bletest.NewCentral(p), WiFi: &commissioner.WiFiNetwork{SSID: "lab", Credentials: "secret12"},
			OnAttestationFailure: attestation.Policy{On: attestation.Accept},
		})
		return err
	}); err != nil {
		t.Fatalf("Pair over BLE: %v", err)
	}
	drv.mu.Lock()
	defer drv.mu.Unlock()
	if len(drv.connects) != 1 || drv.connects[0] != "lab/secret12" {
		t.Fatalf("driver connects %q", drv.connects)
	}
	if len(c.Nodes()) != 1 {
		t.Fatalf("%d nodes", len(c.Nodes()))
	}
}

// TestPairingReportOverBLE: a pairing over BTP records the messages of
// the BLE channel's own exchange manager — PASE and the commissioning
// steps before the device joins the network — beside the BLE candidate;
// the Wi-Fi credentials stay out of the report.
func TestPairingReportOverBLE(t *testing.T) {
	t.Parallel()
	drv := &wifiDriver{}
	site, dev, c := siteController(t, fabrictest.Topology{BLE: true, Configure: func(cfg *node.Config) {
		cfg.Network.WiFi = &node.WiFi{Driver: drv}
	}}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var err error
	_ = site.Run(ctx, func(ctx context.Context) error {
		_, err = c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.WithoutIPSearch(controller.PairOptions{
			BLE: bletest.NewCentral(dev.BLE()), WiFi: &commissioner.WiFiNetwork{SSID: "lab", Credentials: "secret12"},
			OnAttestationFailure: attestation.Policy{On: attestation.Reject},
		}))
		return nil
	})
	id, ok := diagreport.ReportID(err)
	r, found := c.DiagnosticReport(id)
	if !ok || !found || r.Diagnosis.Code != diagreport.CodeAttestationTestDevice {
		t.Fatalf("Pair over BLE: %v, report %v", err, r)
	}
	var pbkdf, pase, invoke bool
	for _, m := range r.Messages {
		switch {
		case m.Session == diagreport.SessionUnsecured && m.Opcode == 0x20 && m.Direction == diagreport.Outbound:
			pbkdf = true
		case m.Session == diagreport.SessionPASE:
			pase = true
			invoke = invoke || (m.ProtocolID == 1 && m.Opcode == 0x08)
		}
	}
	if !pbkdf || !pase || !invoke {
		t.Fatalf("BLE messages: PBKDFParamRequest %v, PASE session %v, invoke %v (%d messages)", pbkdf, pase, invoke, len(r.Messages))
	}
	cands := r.Pairing.Discovery.Candidates
	if len(cands) == 0 || cands[len(cands)-1].Transport != "ble" {
		t.Fatalf("candidates %+v", cands)
	}
	for _, v := range []diagreport.Variant{diagreport.Full, diagreport.Public} {
		b, _ := r.JSON(v)
		if bytes.Contains(b, []byte("secret12")) {
			t.Fatalf("the %s variant holds the Wi-Fi credentials", v)
		}
	}
}
