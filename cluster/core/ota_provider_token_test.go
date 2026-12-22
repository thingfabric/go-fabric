// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"bytes"
	"context"
	"encoding/hex"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// TestOTAProviderNeverLogsTheUpdateToken: the update token authorises
// ApplyUpdateRequest for the offered version, so neither the consent's log
// line nor an attempt's String — which the busy and reset lines log —
// carries it; the length does (fact note
// notes/reads/2026-12-14-fact-ota-camera-report.md §C, §D.4).
func TestOTAProviderNeverLogsTheUpdateToken(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f := newOTAFixture(t, func(c *OTAProviderConfig) { c.Logger = log })
	f.p.cfg.Consent = otaConsentFunc(func() (OTAConsentState, time.Duration) { return OTAConsentGranted, 0 })
	f.src.img.ConsentRequired = true
	r := f.query(t, 7, bdxQuery())
	if r.UpdateToken == nil || len(*r.UpdateToken) == 0 {
		t.Fatalf("no offer: %+v", r)
	}
	tok := hex.EncodeToString(*r.UpdateToken)
	if strings.Contains(strings.ToLower(buf.String()), tok) {
		t.Errorf("the log carries the update token:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "token_bytes=") {
		t.Errorf("the consent line names no token length:\n%s", buf.String())
	}
	a := f.p.mgr.AttemptFor(context.Background(), otaTestPeer, *r.UpdateToken)
	if a == nil {
		t.Fatal("no attempt for the offered token")
	}
	if s := a.String(); strings.Contains(strings.ToLower(s), tok) || !strings.Contains(s, "token of 32 bytes") {
		t.Errorf("attempt String %q", s)
	}
}
