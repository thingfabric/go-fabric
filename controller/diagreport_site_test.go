// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/secure/setup"
)

// pairReport pairs the site's device by code with opts and returns the
// error and the report the attempt left.
func pairReport(t *testing.T, site *fabrictest.Site, c *controller.Controller, code string, opts controller.PairOptions) (*diagreport.Report, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var err error
	_ = site.Run(ctx, func(ctx context.Context) error {
		_, err = c.Pair(ctx, controller.ByCode(code), opts)
		return nil
	})
	sums := c.DiagnosticReports(diagreport.KindPairing)
	if len(sums) == 0 {
		t.Fatalf("no report after Pair: %v", err)
	}
	r, ok := c.DiagnosticReport(sums[0].ID)
	if !ok {
		t.Fatalf("report %s not kept", sums[0].ID)
	}
	if err != nil {
		if id, ok := diagreport.ReportID(err); !ok || id != r.ID {
			t.Fatalf("Pair's error names report %q, want %q: %v", id, r.ID, err)
		}
	}
	return r, err
}

// TestPairingReportOnASite: each pairing leaves one report of the
// pairing kind, newest first, classified from what it observed — a
// device whose test attestation the default policy rejects, a code no
// device answers, a cancel — and the successful
// pairing kept compact, with an observer told of each; the reports
// survive the controller (the store) and a host's section is added.
func TestPairingReportOnASite(t *testing.T) {
	t.Parallel()
	var db *sql.DB
	site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { db = cfg.DB })
	var heard []diagreport.Summary
	stop := c.OnDiagnosticReport(func(_ context.Context, s diagreport.Summary) { heard = append(heard, s) })
	defer stop()
	removeSection := c.AddDiagnosticSection(diagreport.KindPairing, func(_ context.Context, r *diagreport.Report) []diagreport.Section {
		return []diagreport.Section{{Source: "test-host", Title: "Host", Attrs: []diagreport.Attr{{Key: "attempt", Value: r.ID}}}}
	})

	r, err := pairReport(t, site, c, manualCode(t, dev), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Reject}})
	if err == nil || r.Diagnosis.Code != diagreport.CodeAttestationTestDevice || r.Outcome != diagreport.OutcomeFailed {
		t.Fatalf("test attestation: %v, diagnosis %+v", err, r.Diagnosis)
	}
	if !errors.Is(err, commissioner.ErrAttestationRejected) {
		t.Fatalf("the report's error hides the cause: %v", err)
	}
	st := r.FailedStep()
	if st == nil || st.Name != "OperationalCredentials.DeviceAttestation" || st.Data == nil || st.Data.Attestation == nil || st.Data.Attestation.DAC == nil {
		t.Fatalf("attestation step %+v", st)
	}
	if len(r.Messages) == 0 || len(r.Log) == 0 || len(r.Pairing.Discovery.Candidates) == 0 || len(r.Fabrics) != 1 || !r.Fabrics[0].Own {
		t.Fatalf("messages %d, log %d, candidates %d, fabrics %+v", len(r.Messages), len(r.Log), len(r.Pairing.Discovery.Candidates), r.Fabrics)
	}
	if len(r.Sections) != 1 || r.Sections[0].Attrs[0].Value != r.ID {
		t.Fatalf("host sections %+v", r.Sections)
	}
	removeSection()

	nobody, _ := setup.ManualCode((dev.Discriminator()+0x300)%0x1000, dev.Passcode())
	r, err = pairReport(t, site, c, nobody, controller.PairOptions{SearchTimeout: 3 * time.Second})
	if err == nil || (r.Diagnosis.Code != diagreport.CodeDeviceNotFound && r.Diagnosis.Code != diagreport.CodeHostNoIPv6) {
		t.Fatalf("no device: %v, diagnosis %+v", err, r.Diagnosis)
	}
	if !r.Pairing.Discovery.Searched || len(r.Pairing.Discovery.Candidates) != 0 {
		t.Fatalf("discovery %+v", r.Pairing.Discovery)
	}

	cctx, cancelRun := context.WithTimeout(context.Background(), 2*time.Minute)
	_ = site.Run(cctx, func(ctx context.Context) error {
		pctx, cancel := context.WithCancel(ctx)
		defer cancel()
		_, err = c.Pair(pctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{Progress: func(_ context.Context, st controller.PairingStep) {
			if st.Name == "PASE" && st.Phase == controller.PairingStarted {
				cancel()
			}
		}})
		return nil
	})
	cancelRun()
	id, ok := diagreport.ReportID(err)
	r, _ = c.DiagnosticReport(id)
	if !ok || r == nil || r.Diagnosis.Code != diagreport.CodeCancelled || r.Outcome != diagreport.OutcomeCancelled {
		t.Fatalf("cancel: %v, report %+v", err, r)
	}

	// Cancelled while its PBKDFParamRequest waits for the acknowledgement,
	// a pairing sends no failure report (client/handshake.PASE): the device
	// may have taken the request and then refuses another pairing for a
	// minute.
	sctx, cancelStep := context.WithTimeout(context.Background(), time.Minute)
	defer cancelStep()
	if err := site.Step(sctx, time.Minute+time.Second); err != nil {
		t.Fatal(err)
	}
	r, err = pairReport(t, site, c, manualCode(t, dev), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
	if err != nil || r.Outcome != diagreport.OutcomeSucceeded || !r.Compact || r.Messages != nil || r.Log != nil || r.Diagnosis.Code != "" {
		t.Fatalf("success: %v, report outcome %s compact %v", err, r.Outcome, r.Compact)
	}
	if r.Pairing.Discovery.Winner != "ip" {
		t.Fatalf("winner %q", r.Pairing.Discovery.Winner)
	}
	if len(heard) != 4 || heard[0].Code != diagreport.CodeAttestationTestDevice || heard[3].Outcome != diagreport.OutcomeSucceeded {
		t.Fatalf("observer heard %+v", heard)
	}
	// Beside the four pairings, New kept its startup report.
	if all := c.DiagnosticReports(""); len(all) != 5 {
		t.Fatalf("kept %d reports, want the four pairings and the start", len(all))
	}
	sums := c.DiagnosticReports(diagreport.KindPairing)
	if len(sums) != 4 || sums[0].ID != r.ID || len(c.DiagnosticReports("other")) != 0 {
		t.Fatalf("kept %+v", sums)
	}
	ctx, cancelLoad := context.WithTimeout(context.Background(), time.Minute)
	defer cancelLoad()
	loaded, err := controller.LoadDiagnosticReports(ctx, db)
	if err != nil || len(loaded) != 5 || loaded[0].ID != r.ID {
		t.Fatalf("stored %+v, %v", loaded, err)
	}
	if _, ok := c.DiagnosticReport("nope"); ok {
		t.Fatal("an unknown id")
	}
}

// TestPairingReportPasscodeMismatch: a wrong passcode is told by the
// device's key confirmation (Pake2), which the report classifies.
func TestPairingReportPasscodeMismatch(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	wrong := dev.Passcode() + 1
	if wrong == 99999999 || wrong == 12345678 {
		wrong += 2
	}
	code, cerr := setup.ManualCode(dev.Discriminator(), wrong)
	if cerr != nil {
		t.Fatal(cerr)
	}
	r, err := pairReport(t, site, c, code, controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
	if err == nil || r.Diagnosis.Code != diagreport.CodePasscodeMismatch {
		t.Fatalf("wrong passcode: %v, diagnosis %+v", err, r.Diagnosis)
	}

	if st := r.FailedStep(); st == nil || st.Name != "PASE" {
		t.Fatalf("failed step %+v", st)
	}
}

// TestPairingReportHoldsNoSecret: a pairing with a known passcode, a Wi-Fi password and a Thread
// dataset with its network key and PSKc — and the fabric's IPK — leaves no trace of them in
// either variant of its report — JSON or Markdown, the log capture included.
func TestPairingReportHoldsNoSecret(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	networkKey := []byte{0xa1, 0xb2, 0xc3, 0xd4, 0xe5, 0xf6, 0x07, 0x18, 0x29, 0x3a, 0x4b, 0x5c, 0x6d, 0x7e, 0x8f, 0x90}
	pskc := []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x01}
	ds := slices.Concat(
		[]byte{
			0x00, 0x03, 0x00, 0x00, 0x0f, // channel 15
			0x0e, 0x08, 0, 0, 0, 0, 0, 1, 0, 0, // active timestamp
			0x05, 0x10, // network key …
		},
		networkKey,
		[]byte{0x04, 0x10}, // PSKc …
		pskc,
		[]byte{
			0x03, 0x07, 'S', 'e', 'c', 'r', 'e', 't', 'N', // network name
			0x01, 0x02, 0x12, 0x34, // PAN ID
		},
	)
	code := manualCode(t, dev)
	ipk := c.Fabric().IPK
	if len(ipk) != 16 {
		t.Fatalf("the test fabric's IPK has %d bytes", len(ipk))
	}
	secrets := []string{
		strconv.FormatUint(uint64(dev.Passcode()), 10), code, strings.ReplaceAll(code, "-", ""),
		"wifi-pass-Xyzzy-42", hex.EncodeToString(networkKey), strings.ToUpper(hex.EncodeToString(networkKey)),
		hex.EncodeToString(pskc), strings.ToUpper(hex.EncodeToString(pskc)), hex.EncodeToString(ds),
		hex.EncodeToString(ipk), strings.ToUpper(hex.EncodeToString(ipk)), base64.StdEncoding.EncodeToString(ipk),
	}
	opts := []controller.PairOptions{
		{OnAttestationFailure: attestation.Policy{On: attestation.Reject}, WiFi: &controller.WiFiNetwork{SSID: "HomeNet", Credentials: "wifi-pass-Xyzzy-42"}},
		{OnAttestationFailure: attestation.Policy{On: attestation.Reject}, Thread: &controller.ThreadNetwork{OperationalDataset: ds}},
	}
	for i, o := range opts {
		r, _ := pairReport(t, site, c, code, o)
		if len(r.Log) == 0 {
			t.Fatalf("attempt %d captured no log", i)
		}
		for _, v := range []diagreport.Variant{diagreport.Full, diagreport.Public} {
			b, err := r.JSON(v)
			if err != nil {
				t.Fatal(err)
			}
			for _, out := range []string{string(b), r.Markdown(v)} {
				for _, s := range secrets {
					if strings.Contains(out, s) {
						t.Errorf("attempt %d, %s variant: holds the secret %q", i, v, s)
					}
				}
				// The network names are identifiers: in the full variant,
				// hashed in the public one.
				for _, id := range []string{"HomeNet", "SecretN"} {
					if v == diagreport.Public && strings.Contains(out, id) {
						t.Errorf("attempt %d, public variant: holds the network name %q", i, id)
					}
				}
			}
		}
		if i == 1 && (r.Pairing.Input.ThreadChannel == nil || *r.Pairing.Input.ThreadChannel != 15 || r.Pairing.Input.ThreadActiveTimestamp == nil || r.Pairing.Input.ThreadNetworkName != "SecretN") {
			t.Fatalf("thread input %+v", r.Pairing.Input)
		}
	}
}

// TestPairingReportArgumentErrors: an entry that refuses its arguments
// before any step leaves no report and names none.
func TestPairingReportArgumentErrors(t *testing.T) {
	t.Parallel()
	site, _, c := siteController(t, fabrictest.Topology{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var err error
	_ = site.Run(ctx, func(ctx context.Context) error {
		_, err = c.Pair(ctx, controller.ByCode("not a code"), controller.PairOptions{})
		return nil
	})
	if err == nil || len(c.DiagnosticReports(diagreport.KindPairing)) != 0 {
		t.Fatalf("a refused code: %v, reports %d", err, len(c.DiagnosticReports(diagreport.KindPairing)))
	}
	if _, ok := diagreport.ReportID(err); ok {
		t.Fatal("a refused code names a report")
	}
}
