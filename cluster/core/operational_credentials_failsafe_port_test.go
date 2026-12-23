// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
)

// TestOpCredsWithoutFailSafeControlIsRefused pins what a missing fail-safe
// control means: the constructor refuses it — nil or a zero control alike — so no
// server runs whose NOC commands could not see the fail-safe or re-stamp it. A
// control over a disarmed fail-safe gives the four commands that need an armed
// one FailsafeRequired. Earlier a nil [core.OpcredsConfig.FailSafe] skipped the
// guard, so a host that forgot the port ran CSRRequest,
// AddTrustedRootCertificate, AddNOC and UpdateNOC outside any fail-safe;
// until #64 it answered FailsafeRequired, and AddNOC's re-stamp was a
// second port a host could leave out. chip's guard is unconditional —
// OperationalCredentialsCluster.cpp:341 (CSRRequest), :472 (AddNOC), :640
// (UpdateNOC), :760 (AddTrustedRootCertificate) at 043d5633,
// `VerifyOrExit(failSafeContext.IsFailSafeArmed(…), … Status::FailsafeRequired)`.
func TestOpCredsWithoutFailSafeControlIsRefused(t *testing.T) {
	t.Parallel()
	for _, ctl := range []*core.FailSafeControl{nil, {}} {
		if _, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: newFakeStore(), FailSafe: ctl, SupportedFabrics: 5}); err == nil {
			t.Fatalf("NewOperationalCredentials with FailSafe %v succeeded, want an error", ctl)
		}
	}
	type statusCoder interface{ MatterStatusCode() contract.Status }
	for _, tc := range []struct {
		name    string
		command datatype.CommandID
		fields  any
	}{
		{"CSRRequest", 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}},
		{"AddNOC", 0x06, opcredsdef.AddNocRequest{IpkValue: make([]byte, 16), AdminVendorId: 0xFFF1}},
		{"UpdateNOC", 0x07, opcredsdef.UpdateNocRequest{}},
		{"AddTrustedRootCertificate", 0x0B, opcredsdef.AddTrustedRootCertificateRequest{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Store: newFakeStore(), FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
			if err != nil {
				t.Fatalf("NewOperationalCredentials: %v", err)
			}
			// The request arrives on a session: the commands that sign refuse
			// one without its attestation challenge before they look at the
			// fail-safe (matter.js asserts the session first,
			// OperationalCredentialsServer.ts:127 at effbe2151).
			_, err = oc.MatterInvoke(sessionChallengeCtx(context.Background()), tc.command, tc.fields)
			var sc statusCoder
			if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusFailsafeRequired {
				t.Fatalf("%s with a disarmed fail-safe = %v, want FailsafeRequired (0xCA)", tc.name, err)
			}
		})
	}
}

// TestOpCredsWithDisarmedFailSafePortFailsClosed is the wired half of the
// test above: a fail-safe port that is present but reports "not armed"
// must give the four commands FailsafeRequired as well — chip's guard
// asks IsFailSafeArmed, not whether a port exists (the lines above). The
// UpdateNOC case also leaves a CSR key for UpdateNOC in place from a
// window that has since closed: without the armed check UpdateNOC would
// go on to consume it.
func TestOpCredsWithDisarmedFailSafePortFailsClosed(t *testing.T) {
	t.Parallel()
	type statusCoder interface{ MatterStatusCode() contract.Status }
	for _, tc := range []struct {
		name       string
		command    datatype.CommandID
		fields     any
		pendingCSR bool
	}{
		{"CSRRequest", 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}, false},
		{"AddNOC", 0x06, opcredsdef.AddNocRequest{IpkValue: make([]byte, 16), AdminVendorId: 0xFFF1}, false},
		{"UpdateNOC", 0x07, opcredsdef.UpdateNocRequest{}, false},
		{"UpdateNOC with a CSR key left from a closed window", 0x07, opcredsdef.UpdateNocRequest{}, true},
		{"AddTrustedRootCertificate", 0x0B, opcredsdef.AddTrustedRootCertificateRequest{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var armed atomic.Bool
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
				Store:            newFakeStore(),
				SupportedFabrics: 5,
				FailSafe: core.FuncFailSafe(func() (datatype.FabricIndex, bool) {
					if armed.Load() {
						return 1, true
					}
					return 0, false
				}),
			})
			if err != nil {
				t.Fatalf("NewOperationalCredentials: %v", err)
			}
			ctx := context.Background()
			if tc.pendingCSR {
				// A CSR for UpdateNOC is issued over CASE on the fabric the
				// window was armed for.
				ctx = core.WithInvokeSessionID(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 100)
				armed.Store(true)
				issueCSRPendingPubKey(ctx, t, oc, true)
				armed.Store(false)
			}
			_, err = oc.MatterInvoke(sessionChallengeCtx(ctx), tc.command, tc.fields)
			var sc statusCoder
			if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusFailsafeRequired {
				t.Fatalf("%s with a disarmed fail-safe port = %v, want FailsafeRequired (0xCA)", tc.name, err)
			}
		})
	}
}

// TestZeroFailSafeControlArmsNothing: a control no server made never says it
// armed a fail-safe. The node keeps a PASE session only when its arm
// succeeded, so a silent nil would leave one without a fail-safe.
func TestZeroFailSafeControlArmsNothing(t *testing.T) {
	t.Parallel()
	for name, arm := range map[string]func(c *core.FailSafeControl) error{
		"ArmOnPaseSession": func(c *core.FailSafeControl) error { return c.ArmOnPaseSession(context.Background(), 1) },
		"ArmFailSafeFor":   func(c *core.FailSafeControl) error { return c.ArmFailSafeFor(context.Background(), 60, 0) },
	} {
		var err error
		panicked := func() (p bool) {
			defer func() { p = recover() != nil }()
			err = arm(&core.FailSafeControl{})
			return false
		}()
		if !panicked && err == nil {
			t.Errorf("%s of a zero control succeeded", name)
		}
	}
}
