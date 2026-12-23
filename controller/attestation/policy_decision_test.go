// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
)

// TestPolicyDecisionTable: a policy without a function decides alike for a
// finding of any level, and logs one line for each finding.
func TestPolicyDecisionTable(t *testing.T) {
	t.Parallel()
	kinds := map[string][]attestation.Finding{
		"info and warning": {
			{Level: attestation.LevelInfo, Check: attestation.CertificationTypeTest, Message: "a"},
			{Level: attestation.LevelWarning, Check: attestation.CertificationTypeProvisional, Message: "b"},
		},
		"recoverable": {{Level: attestation.LevelError, Check: attestation.TrustedAsTestCertificate, Message: "c"}},
		"hard": {
			{Level: attestation.LevelInfo, Check: attestation.PaaTrustStoreTimeMismatch, Message: "d"},
			{Level: attestation.LevelError, Check: attestation.CertificateRevoked, Message: "e"},
		},
		"another error": {{Level: attestation.LevelError, Check: attestation.ValidationError, Message: "f"}},
	}
	for _, p := range []struct {
		name    string
		policy  attestation.Policy
		proceed bool
		log     string
	}{
		{"zero", attestation.Policy{}, false, "level=INFO msg=matter.controller.attestation.finding_rejecting"},
		{"accept unjudged", attestation.Policy{On: attestation.AcceptUnjudged}, true, "level=WARN msg=matter.controller.attestation.finding_accepted_for_backward_compatibility"},
		{"accept", attestation.Policy{On: attestation.Accept}, true, "level=INFO msg=matter.controller.attestation.finding_accepted_by_policy"},
		{"reject", attestation.Policy{On: attestation.Reject}, false, "level=INFO msg=matter.controller.attestation.finding_rejecting"},
		{"a value out of range", attestation.Policy{On: 200}, false, "level=INFO msg=matter.controller.attestation.finding_rejecting"},
	} {
		for kind, findings := range kinds {
			var buf bytes.Buffer
			proceed, reason, err := p.policy.Resolve(t.Context(), findings, slog.New(slog.NewTextHandler(&buf, nil)))
			if proceed != p.proceed || reason != "" || err != nil {
				t.Errorf("%s, %s: (%v, %q, %v), want %v", p.name, kind, proceed, reason, err, p.proceed)
			}
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			if len(lines) != len(findings) {
				t.Errorf("%s, %s: %d log lines for %d findings", p.name, kind, len(lines), len(findings))
				continue
			}
			for i, f := range findings {
				if want := p.log + " check=" + string(f.Check) + " message=" + f.Message; !strings.HasSuffix(lines[i], want) {
					t.Errorf("%s, %s: log %q, want %q", p.name, kind, lines[i], want)
				}
			}
		}
	}
}

// TestRejectIsTheZeroDecision: the order of the constants is what makes a
// forgotten policy refuse.
func TestRejectIsTheZeroDecision(t *testing.T) {
	t.Parallel()
	if attestation.OnFindings(0) != attestation.Reject || (attestation.Policy{}).On != attestation.Reject {
		t.Error("the zero value is not Reject")
	}
}

// TestDecideAloneDecides: with a function set the other field is not looked
// at, the function sees every finding at once and its three answers are
// returned as they are, unlogged.
func TestDecideAloneDecides(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	findings := []attestation.Finding{{Level: attestation.LevelInfo}, {Level: attestation.LevelError}}
	type answer struct {
		proceed bool
		reason  string
		err     error
	}
	for _, base := range []attestation.Policy{{}, {On: attestation.Accept}, {On: attestation.Reject}} {
		for _, want := range []answer{{true, "", nil}, {false, "", nil}, {false, "no", nil}, {false, "", boom}} {
			var buf bytes.Buffer
			calls := 0
			p := base
			p.Decide = func(_ context.Context, got []attestation.Finding) (bool, string, error) {
				calls++
				if len(got) != len(findings) {
					t.Errorf("the function sees %d findings, want %d", len(got), len(findings))
				}
				return want.proceed, want.reason, want.err
			}
			proceed, reason, err := p.Resolve(t.Context(), findings, slog.New(slog.NewTextHandler(&buf, nil)))
			if (answer{proceed, reason, err}) != want || calls != 1 || buf.Len() != 0 {
				t.Errorf("(%v, %q, %v) after %d calls, log %q; want %+v", proceed, reason, err, calls, buf.String(), want)
			}
		}
	}
}
