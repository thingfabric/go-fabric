// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"path/filepath"
	"testing"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/node"
)

// TestEachPathClearsThePendingCredentialState: OperationalCredentials' pending state
// — the CSR a commissioning left — is cleared by three paths the node wires between
// GeneralCommissioning and OperationalCredentials (root.go): P1
// CommissioningComplete's commit (CommitFailSafe; on a Wi-Fi node after the
// Wi-Fi server's PrepareCommit), P2 a fresh fail-safe's start (PrepareFreshFailSafe)
// and P3 the fail-safe's expiry (OnFailSafeExpiry). The only way to see
// the state from outside is an AddNOC under a new fail-safe answering
// MissingCsr, and the arm of that fail-safe runs P2 — so the example's
// test (examples/reference-bridge/wiring_test.go) sees P1 only through
// P2. Here each scenario runs with the masking hook left unwired, once
// with the path under test wired (MissingCsr) and once without it (the
// CSR survives: the scenario would see a lost path).
func TestEachPathClearsThePendingCredentialState(t *testing.T) {
	t.Parallel()
	const (
		complete = iota
		expire
	)
	cases := []struct {
		name string
		wifi bool
		// how the commissioning's fail-safe ends
		end int
		// the hook under test, and the one that would mask it
		path, mask node.FailSafeHooksForTest
	}{
		{"P1 CommissioningComplete's commit", false, complete, node.FailSafeHookCommit, node.FailSafeHookStarting},
		{"P1 CommissioningComplete's commit on a Wi-Fi node", true, complete, node.FailSafeHookCommit, node.FailSafeHookStarting},
		{"P2 a fresh fail-safe's start", false, complete, node.FailSafeHookStarting, node.FailSafeHookCommit},
		{"P3 the fail-safe's expiry", false, expire, node.FailSafeHookExpiry, node.FailSafeHookStarting},
	}
	for _, tc := range cases {
		for _, wired := range []bool{true, false} {
			name := tc.name + "/wired"
			without := tc.mask
			if !wired {
				name = tc.name + "/unwired"
				without |= tc.path
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
				if tc.wifi {
					cfg.Network.WiFi = &node.WiFi{Driver: acceptingWiFi{}}
				}
				node.WithoutFailSafeHooks(&cfg, without)
				status := pendingCSRAfter(t, newNode(t, cfg).Root(), tc.end == expire)
				if wired && status != opcredsdef.NodeOperationalCertStatusMissingCsr {
					t.Fatalf("AddNOC under the next fail-safe = status %d, want MissingCsr (%d): the path left the finished commissioning's CSR pending",
						status, opcredsdef.NodeOperationalCertStatusMissingCsr)
				}
				if !wired && status == opcredsdef.NodeOperationalCertStatusMissingCsr {
					t.Fatal("AddNOC under the next fail-safe answered MissingCsr with the path unwired: another path cleared the CSR, the scenario does not see this one")
				}
			})
		}
	}
}

// pendingCSRAfter runs a commissioning's credential steps on root — a
// fail-safe armed, a CSR issued — ends that fail-safe by
// CommissioningComplete or by its expiry, arms the next one as a PASE
// establishment does, gives it a trusted root and answers the status of an
// AddNOC under it: MissingCsr when the CSR was cleared.
func pendingCSRAfter(t *testing.T, root *node.RootClusters, expire bool) opcredsdef.NodeOperationalCertStatusEnum {
	t.Helper()
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	const fabric = 1
	if err := node.FailSafeOf(root).ArmFailSafeFor(ctx, 60, fabric); err != nil {
		t.Fatalf("ArmFailSafeFor: %v", err)
	}
	// CSRRequest signs over the invoking session's attestation challenge,
	// which the bridge stamps on a real invoke.
	csrCtx := mattercore.WithInvokeAttestationChallenge(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric}), make([]byte, 16))
	if _, err := root.OperationalCredentials.MatterInvoke(csrCtx, 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}); err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}
	if expire {
		node.FailSafeOf(root).ExpireFailSafe(ctx)
	} else {
		raw, err := root.GeneralCommissioning.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric}), 0x04, nil)
		if err != nil {
			t.Fatalf("CommissioningComplete: %v", err)
		}
		if resp, ok := raw.(gencommdef.CommissioningCompleteResponse); !ok || resp.ErrorCode != gencommdef.CommissioningErrorOk {
			t.Fatalf("CommissioningComplete = %#v, want ErrorCode OK", raw)
		}
	}
	if err := node.FailSafeOf(root).ArmOnPaseSession(ctx, 0); err != nil { // session 0: the unnamed arm
		t.Fatalf("the PASE arm: %v", err)
	}
	// AddNOC checks the trusted root before the CSR (matter.js's order):
	// without one it answers "no trusted root" whether or not the CSR
	// survived.
	// The root and the NOC come over the PASE session that armed.
	pase := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModePASE})
	authority, err := ca.New(context.Background(), ca.Config{})
	if err != nil {
		t.Fatalf("ca.New: %v", err)
	}
	if _, err := root.OperationalCredentials.MatterInvoke(pase, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: authority.RootCert()}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}
	raw, err := root.OperationalCredentials.MatterInvoke(pase, 0x06, opcredsdef.AddNocRequest{NocValue: []byte{0x15}, IpkValue: make([]byte, 16), AdminVendorId: 0xFFF1})
	if err != nil {
		t.Fatalf("AddNOC: %v", err)
	}
	resp, ok := raw.(opcredsdef.NocResponse)
	if !ok {
		t.Fatalf("AddNOC returned %T, want NOCResponse", raw)
	}
	return resp.StatusCode
}
