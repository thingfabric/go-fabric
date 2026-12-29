// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2024 Project CHIP Authors, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package node_test

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
)

// The commissionee side's pairing report: one report per attempt,
// classified by the matrix of diagreport.

// awaitDeviceReport waits, moving the site's clock, for a device-side
// pairing report of dev that want accepts, and returns it.
func awaitDeviceReport(t *testing.T, site *fabrictest.Site, dev *fabrictest.Device, what string, want func(diagreport.Summary) bool) *diagreport.Report {
	t.Helper()
	var got *diagreport.Report
	err := site.Eventually(bleCtx(t), what, func() bool {
		kept := dev.Node().DiagnosticReports(diagreport.KindPairing)
		for i := range kept {
			s := &kept[i]
			if s.Role == diagreport.RoleDevice && want(*s) {
				got, _ = dev.Node().DiagnosticReport(s.ID)
				return got != nil
			}
		}
		return false
	})
	if err != nil {
		all := dev.Node().DiagnosticReports("")
		codes := make([]string, 0, len(all))
		for i := range all {
			codes = append(codes, string(all[i].Outcome)+":"+string(all[i].Code))
		}
		t.Fatalf("%v; kept %v", err, codes)
	}
	return got
}

func withCode(c diagreport.Code) func(diagreport.Summary) bool {
	return func(s diagreport.Summary) bool { return s.Code == c }
}

// TestNodeDiagnosticReportCommissioned: a commissioning over IP leaves a
// succeeded report with the commands answered, CASE on the new fabric and
// the ecosystem AddNOC named.
func TestNodeDiagnosticReportCommissioned(t *testing.T) {
	site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
	c := site.AddController(fabrictest.ControllerOptions{})
	dev := site.AddDevice(fabrictest.Topology{})
	var seen []diagreport.Summary
	var mu sync.Mutex
	unsub := dev.Node().OnDiagnosticReport(func(_ context.Context, s diagreport.Summary) {
		mu.Lock()
		seen = append(seen, s)
		mu.Unlock()
	})
	defer unsub()
	if _, err := c.Commission(bleCtx(t), dev, fabrictest.CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	r := awaitDeviceReport(t, site, dev, "the succeeded report", func(s diagreport.Summary) bool { return s.Outcome == diagreport.OutcomeSucceeded })
	cm := r.Commissionee
	if cm == nil || cm.End != "commissioned" || cm.Operational.CASEAt.IsZero() || cm.AdminVendorID == nil || cm.Ecosystem == "" {
		t.Fatalf("body %+v", cm)
	}
	names := map[string]bool{}
	for _, cmd := range cm.Commands {
		names[cmd.Name] = true
	}
	for _, want := range []string{"ArmFailSafe", "AttestationRequest", "CSRRequest", "AddTrustedRootCertificate", "AddNOC", "CommissioningComplete"} {
		if !names[want] {
			t.Errorf("command %s missing: %v", want, names)
		}
	}
	if cm.Window.Kind != "basic" || len(cm.Attempts) == 0 || cm.Attempts[len(cm.Attempts)-1].Result != diagreport.AttemptEstablished {
		t.Fatalf("window %+v attempts %+v", cm.Window, cm.Attempts)
	}
	if !r.Compact {
		t.Fatal("a succeeded report is kept compact")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("OnDiagnosticReport heard nothing")
	}
}

// TestNodeDiagnosticReportWrongPasscode: a controller with a wrong setup
// code answers our Pake2 with InvalidParam: the report says
// passcode-attempts.
func TestNodeDiagnosticReportWrongPasscode(t *testing.T) {
	site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
	c := site.AddController(fabrictest.ControllerOptions{})
	dev := site.AddDevice(fabrictest.Topology{})
	if _, err := c.Commission(bleCtx(t), dev, fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) {
		o.Passcode = 11223344
	}}); err == nil {
		t.Fatal("a wrong passcode commissioned")
	}
	r := awaitDeviceReport(t, site, dev, "the wrong-passcode report", withCode(diagreport.CodePasscodeAttempts))
	a := r.Commissionee.Attempts[len(r.Commissionee.Attempts)-1]
	if a.LastSent != "Pake2" || a.Reason != "peer-rejected-confirmation" {
		t.Fatalf("attempt %+v", a)
	}
}

// paseInvoke runs ArmFailSafe and AttestationRequest over a PASE session
// to dev, then the commands of then.
func paseInvoke(t *testing.T, site *fabrictest.Site, c *fabrictest.Controller, dev *fabrictest.Device, then ...uint16) {
	t.Helper()
	pair, err := c.PASE(bleCtx(t), dev)
	if err != nil {
		t.Fatal(err)
	}
	run := func(what string, fn func(ctx context.Context) error) {
		if err := site.Run(bleCtx(t), fn); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	run("ArmFailSafe", func(ctx context.Context) error {
		_, err := fabrictest.Invoke(ctx, pair, 0, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
		return err
	})
	run("AttestationRequest", func(ctx context.Context) error {
		_, err := fabrictest.Invoke(ctx, pair, 0, opcredsdef.AttestationRequestRequest{AttestationNonce: make([]byte, 32)})
		return err
	})
	for _, s := range then {
		run("ArmFailSafe "+strconv.Itoa(int(s)), func(ctx context.Context) error {
			_, err := fabrictest.Invoke(ctx, pair, 0, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: s})
			return err
		})
	}
}

// TestNodeDiagnosticReportStoppedAfterAttestation: a controller that
// disarms the fail-safe after the attestation — at once, or after it
// extended the fail-safe, as chip's commissioner does while its delegate
// decides on a failed attestation (ExtendArmFailSafeForDeviceAttestation,
// CHIPDeviceController.cpp:1808-1839 at 043d5633) — is
// stopped after attestation, and the allow-uncertified step is offered on
// the controller's side.
func TestNodeDiagnosticReportStoppedAfterAttestation(t *testing.T) {
	for _, tc := range []struct {
		name string
		then []uint16
		sub  string
	}{
		{"disarmed", []uint16{0}, "Sub-signal: disarmed."},
		{"disarmed after extension", []uint16{300, 0}, "disarmed-after-extension"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
			c := site.AddController(fabrictest.ControllerOptions{})
			dev := site.AddDevice(fabrictest.Topology{})
			paseInvoke(t, site, c, dev, tc.then...)
			r := awaitDeviceReport(t, site, dev, "the report", withCode(diagreport.CodeControllerStoppedAfterAttestation))
			if !strings.Contains(strings.Join(r.Diagnosis.Evidence, " "), tc.sub) {
				t.Fatalf("evidence %q", r.Diagnosis.Evidence)
			}
			found := false
			for _, s := range r.Diagnosis.Steps {
				found = found || s.ID == "controller-allow-uncertified"
			}
			if !found || r.Commissionee.End != "disarmed" {
				t.Fatalf("diagnosis %+v end %q", r.Diagnosis, r.Commissionee.End)
			}
		})
	}
}

// TestNodeDiagnosticReportControllerStops: a controller that stops at a
// step of the flow — before the operational reconnect, before
// CommissioningComplete — leaves the device's fail-safe to its timer.
func TestNodeDiagnosticReportControllerStops(t *testing.T) {
	for _, tc := range []struct {
		step      string
		afterCASE bool
		want      diagreport.Code
	}{
		// The commissioner disarms the fail-safe when its flow fails after
		// AddNOC: a deliberate stop, not "never operational".
		{"Reconnect", false, diagreport.CodeControllerStoppedEarly},
		{"GeneralCommissioning.Complete", true, diagreport.CodeCommissioningCompleteMissing},
	} {
		t.Run(tc.step, func(t *testing.T) {
			site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
			c := site.AddController(fabrictest.ControllerOptions{})
			// The device's CASE session, announced once the device
			// completed its establishment (issue 814).
			opened := make(chan struct{}, 1)
			dev := site.AddDevice(fabrictest.Topology{Configure: func(cfg *node.Config) {
				prev := cfg.Observers.OnSessionOpened
				cfg.Observers.OnSessionOpened = func(_ context.Context, s node.SessionInfo) {
					if prev != nil {
						prev(context.Background(), s)
					}
					select {
					case opened <- struct{}{}:
					default:
					}
				}
			}})
			ctx, cancel := context.WithCancel(bleCtx(t))
			defer cancel()
			if _, err := c.Commission(ctx, dev, fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) {
				o.Progress = func(_ context.Context, s commissioner.Step) {
					if s.Name != tc.step || s.Phase != commissioner.StepStarted {
						return
					}
					if tc.afterCASE {
						// The controller reaches this step once it read the
						// Sigma3's Success; the device marks the session
						// established only after that Success's first
						// transmission went out (bridge/securechannel.go,
						// completeEstablishment after the send;
						// caseEstablishment.complete, node/security.go), so
						// the controller can read it first, and a stop here
						// could undo the fabric — an invoke after the stop
						// removes it — before the device's record saw CASE,
						// and the report would
						// read controller-never-operational. Wait for the
						// device's own announcement of the session.
						select {
						case <-opened:
						case <-ctx.Done():
						}
					}
					cancel()
				}
			}}); err == nil {
				t.Fatal("the cancelled commissioning succeeded")
			}
			awaitDeviceReport(t, site, dev, "the report", withCode(tc.want))
		})
	}
}

// TestNodeDiagnosticReportRevoked: a revoke while PASE holds the
// fail-safe cancels the attempt; it names no controller code.
func TestNodeDiagnosticReportRevoked(t *testing.T) {
	site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
	c := site.AddController(fabrictest.ControllerOptions{})
	dev := site.AddDevice(fabrictest.Topology{})
	if _, err := c.PASE(bleCtx(t), dev); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(bleCtx(t), "the PASE fail-safe", func() bool {
		return dev.Node().Root().GeneralCommissioning.FailSafeArmed()
	}); err != nil {
		t.Fatal(err)
	}
	if err := dev.Node().Bridge().CommissioningWindow().RevokeWindow(bleCtx(t)); err != nil {
		t.Fatal(err)
	}
	r := awaitDeviceReport(t, site, dev, "the revoked report", withCode(diagreport.CodeCancelled))
	if r.Commissionee.End != "revoked" || r.Outcome != diagreport.OutcomeCancelled {
		t.Fatalf("end %q outcome %s", r.Commissionee.End, r.Outcome)
	}
}

// TestNodeDiagnosticReportBLETransportFailed: a central that connects and
// never subscribes is closed by the handshake bound — chip's
// BLE_ERROR_RECEIVE_TIMED_OUT.
func TestNodeDiagnosticReportBLETransportFailed(t *testing.T) {
	site, dev, _ := bleSite(t, joinWiFi{})
	radioState(t, site, dev.BLE().Radio(), true, "the uncommissioned node on BLE")
	if err := site.Run(bleCtx(t), func(ctx context.Context) error {
		_, err := bletest.NewCentral(dev.BLE()).Connect(ctx, ble.Peripheral{Address: dev.BLE().Address})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := awaitDeviceReport(t, site, dev, "the BLE report", withCode(diagreport.CodeBLETransportFailed))
	if n := len(r.Commissionee.BLE); n == 0 || r.Commissionee.BLE[n-1].Reason != "receive-timed-out" {
		t.Fatalf("ble %+v", r.Commissionee.BLE)
	}
}

// wifiFail is a Wi-Fi driver whose join fails with status and reason.
type wifiFail struct {
	joinWiFi
	status uint8
	reason int32
}

func (w wifiFail) ConnectNetwork(context.Context, []byte, []byte) (status uint8, debugText string, errorValue int32) {
	return w.status, "disconnected, reason " + strconv.Itoa(int(w.reason)), w.reason
}

// TestNodeDiagnosticReportWiFi: a failed join over BLE is classified from
// the driver's answer, recorded where the server received it (the
// attributes are cleared on the rollback): an authentication reason, and
// a network not found.
func TestNodeDiagnosticReportWiFi(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status uint8
		reason int32
		want   diagreport.Code
	}{
		{"auth", 12, -15, diagreport.CodeNetworkAuthFailed},
		{"not found", 5, 0, diagreport.CodeNetworkNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
			c := site.AddController(fabrictest.ControllerOptions{})
			dev := site.AddDevice(fabrictest.Topology{BLE: true, Configure: func(cfg *node.Config) {
				cfg.Network.WiFi = &node.WiFi{Driver: wifiFail{status: tc.status, reason: tc.reason}}
			}})
			if err := commissionOverBLE(t, site, dev, c, nil); err == nil {
				t.Fatal("a failed join commissioned")
			}
			r := awaitDeviceReport(t, site, dev, "the Wi-Fi report", withCode(tc.want))
			if len(r.Commissionee.Network) == 0 && !hasCommand(r, "ConnectNetwork") {
				t.Fatalf("no connect recorded: %+v", r.Commissionee)
			}
		})
	}
}

func hasCommand(r *diagreport.Report, name string) bool {
	for i := range r.Commissionee.Commands {
		if r.Commissionee.Commands[i].Name == name {
			return true
		}
	}
	return false
}

// TestNodeDiagnosticReportLeaksNoSecret: a full BLE + Wi-Fi commissioning
// that fails at the join, its log captured at Debug, holds neither the
// node's passcode and codes nor the Wi-Fi credentials, in either variant.
func TestNodeDiagnosticReportLeaksNoSecret(t *testing.T) {
	site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.DiscardHandler)})
	c := site.AddController(fabrictest.ControllerOptions{})
	dev := site.AddDevice(fabrictest.Topology{BLE: true, Configure: func(cfg *node.Config) {
		cfg.Network.WiFi = &node.WiFi{Driver: wifiFail{status: 12, reason: 2}}
		cfg.Logger = slog.New(slog.NewTextHandler(new(strings.Builder), &slog.HandlerOptions{Level: slog.LevelError}))
	}})
	codes, ok := dev.Node().WindowCodes()
	if !ok {
		t.Fatal("no window codes")
	}
	var ch *ble.Channel
	if err := site.Run(bleCtx(t), func(ctx context.Context) (err error) {
		ch, err = ble.Dial(ctx, bletest.NewCentral(dev.BLE()), ble.Peripheral{Address: dev.BLE().Address}, ble.DialOptions{Version: versiontest.Profile()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Commission(bleCtx(t), dev, fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) {
		o.Addresses, o.Channel = nil, ch
		o.WiFiNetwork = &commissioner.WiFiNetwork{SSID: "lab", Credentials: "hunter2-wifi-psk"}
		o.OnAttestationFailure = attestation.Policy{On: attestation.Accept}
	}}); err == nil {
		t.Fatal("a failed join commissioned")
	}
	r := awaitDeviceReport(t, site, dev, "the report", withCode(diagreport.CodeNetworkAuthFailed))
	if len(r.Log) == 0 {
		t.Fatal("the capture recorded no log")
	}
	secrets := []string{strconv.Itoa(int(dev.Passcode())), codes.QR, strings.TrimPrefix(codes.QR, "MT:"), codes.Manual, "hunter2-wifi-psk"}
	for _, v := range []diagreport.Variant{diagreport.Full, diagreport.Public} {
		b, err := r.JSON(v)
		if err != nil {
			t.Fatal(err)
		}
		out := string(b) + r.Markdown(v)
		for _, s := range secrets {
			if strings.Contains(out, s) {
				t.Errorf("%s variant holds %q", v, s)
			}
		}
	}
	pub, _ := r.JSON(diagreport.Public)
	if strings.Contains(string(pub), `"lab"`) {
		t.Error("the public variant names the SSID")
	}
}
