// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
)

// TestPolicyTable: matter.js #resolveAttestationFindings
// (ControllerCommissioningFlow.ts:1461-1488 at effbe2151).
func TestPolicyTable(t *testing.T) {
	t.Parallel()
	findings := []attestation.Finding{{Level: attestation.LevelWarning, Check: attestation.CertificationTypeProvisional, Message: "m"}}
	boom := errors.New("boom")
	rows := []struct {
		name    string
		policy  attestation.Policy
		proceed bool
		reason  string
		err     error
	}{
		{"zero rejects", attestation.Policy{}, false, "", nil},
		{"undefined accepts (backward compatible)", attestation.Policy{On: attestation.AcceptUnjudged}, true, "", nil},
		{"true accepts", attestation.Policy{On: attestation.Accept}, true, "", nil},
		{"false rejects", attestation.Policy{On: attestation.Reject}, false, "", nil},
		{"function true", attestation.Policy{Decide: func(context.Context, []attestation.Finding) (bool, string, error) { return true, "", nil }}, true, "", nil},
		{"function false", attestation.Policy{Decide: func(context.Context, []attestation.Finding) (bool, string, error) { return false, "", nil }}, false, "", nil},
		{"function string", attestation.Policy{Decide: func(context.Context, []attestation.Finding) (bool, string, error) { return false, "no", nil }}, false, "no", nil},
		{"function throws", attestation.Policy{Decide: func(context.Context, []attestation.Finding) (bool, string, error) { return false, "", boom }}, false, "", boom},
		{"function decides over the boolean", attestation.Policy{On: attestation.Reject, Decide: func(context.Context, []attestation.Finding) (bool, string, error) { return true, "", nil }}, true, "", nil},
	}
	for _, r := range rows {
		proceed, reason, err := r.policy.Resolve(context.Background(), findings, nil)
		if proceed != r.proceed || reason != r.reason || !errors.Is(err, r.err) {
			t.Errorf("%s: (%v, %q, %v), want (%v, %q, %v)", r.name, proceed, reason, err, r.proceed, r.reason, r.err)
		}
	}
	e := &attestation.Error{Check: attestation.CertificateRevoked, Message: "m", Err: boom}
	if !errors.Is(e, boom) || e.Error() != "attestation: CertificateRevoked: m" {
		t.Fatalf("Error %q", e.Error())
	}
}
