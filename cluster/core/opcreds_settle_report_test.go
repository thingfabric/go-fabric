// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"reflect"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// A NOC command that finds a row an earlier rollback could not land
// settles it at its entry; the fabric-removed hook of that settle runs
// after nocMu is released, as the rule at nocMu says, so a host hook that
// calls back into the server does not block.
func TestSettleReportRunsWithoutNOCLock(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		fabric datatype.FabricIndex // the accessing fabric and the fail-safe's
		cmd    datatype.CommandID
		fields any
	}{
		{"AddNOC", 0, 0x06, opcredsdef.AddNocRequest{IpkValue: make([]byte, 16), AdminVendorId: 0xFFF1}},
		{"UpdateNOC", 1, 0x07, opcredsdef.UpdateNocRequest{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := newFakeStore()
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(tc.fabric)})
			if err != nil {
				t.Fatal(err)
			}
			ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
			if _, err := st.AddFabric(ctx, mstore.FabricRecord{FabricID: 1, RootPublicKey: []byte{4, 1}}); err != nil {
				t.Fatal(err)
			}
			// A row an earlier rollback could not land: still pending.
			if _, err := st.AddFabric(ctx, mstore.FabricRecord{FabricID: 2, RootPublicKey: []byte{4, 2}, Pending: mstore.FabricPendingAdd}); err != nil {
				t.Fatal(err)
			}
			var called, free bool
			oc.OnFabricRemoved(func(context.Context, datatype.FabricIndex) {
				called = true
				free = oc.NOCLockFree()
			})
			if tc.fabric != 0 {
				ctx = contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: tc.fabric})
			}
			if _, err := oc.MatterInvoke(ctx, tc.cmd, tc.fields); err != nil {
				t.Logf("%s: %v", tc.name, err)
			}
			if !called {
				t.Fatal("the settle reported no removal")
			}
			if !free {
				t.Error("the fabric-removed hook of the settle ran with nocMu held")
			}
		})
	}
}

// A fail-safe that ends between AddTrustedRootCertificate's fail-safe
// check and its store of the root waits for the command (nocMu) and then
// clears the root: no root outlives the window that admitted it.
func TestAddTrustedRootExpiryInBetweenLeavesNoRoot(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
	if err != nil {
		t.Fatal(err)
	}
	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootRaw := buildCoreSignedCert(t, rootPriv, true, rootPriv)
	var expired <-chan struct{}
	var once sync.Once
	oc.ReplaceFailSafeForTest(core.FuncFailSafe(func() (datatype.FabricIndex, bool) {
		first := false
		once.Do(func() { first = true })
		if !first {
			return 0, true
		}
		// The window ends while the command is at its fail-safe check: the
		// rollback either waits for the command (it holds nocMu) or runs
		// to its end before the command goes on.
		done, waits := expireAgainstNOC(ctx, t, oc)
		if !waits {
			t.Error("the expiry did not wait for AddTrustedRootCertificate")
		}
		expired = done
		return 0, true
	}))
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: rootRaw}); err != nil {
		t.Fatal(err)
	}
	<-expired
	v, _ := oc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
	if roots := reflect.ValueOf(v); roots.Len() != 0 {
		t.Errorf("TrustedRootCertificates after the window ended = %d entries, want none", roots.Len())
	}
}

// UpdateFabricLabel without an accessing fabric answers UnsupportedAccess
// on a direct call after an AddNOC: the fabric the last AddNOC installed
// never stands in for the request's. UpdateNOC lost the same fallback; its
// own guards refuse a request without a fabric before it (the CSR for an
// update needs one, and a session fabric 0 does not match a fabric's
// fail-safe).
func TestFabricScopedOpcredsCommandsWithoutFabricAreRefused(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	st := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{RootCaCertificate: buildCoreSignedCert(t, rootPriv, true, rootPriv)}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}
	pendingPub := issueCSRPendingPubKey(ctx, t, oc, false)
	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue: buildCoreSignedCertForPubKey(t, pendingPub, false, rootPriv, testDefaultFabricID, testDefaultNodeID),
		IpkValue: make([]byte, 16), CaseAdminSubject: uint64(testDefaultNodeID), AdminVendorId: 0xFFF1,
	})
	if noc, ok := nocAnswerOf(resp); err != nil || !ok || noc.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("AddNOC = %#v, %v", resp, err)
	}
	for _, c := range []struct {
		name   string
		cmd    datatype.CommandID
		fields any
	}{
		{"UpdateFabricLabel", 0x09, opcredsdef.UpdateFabricLabelRequest{Label: "relabelled"}},
	} {
		_, err := oc.MatterInvoke(ctx, c.cmd, c.fields)
		if got := specserver.StatusOf(err); got != contract.StatusUnsupportedAccess {
			t.Errorf("%s without an accessing fabric: %v (status %v), want UnsupportedAccess", c.name, err, got)
		}
	}
	fabrics, err := st.ListFabrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range fabrics {
		if fabrics[i].Label != "" {
			t.Errorf("fabric %d relabelled to %q", fabrics[i].FabricIndex, fabrics[i].Label)
		}
	}
}

// removeFabricFailStore fails the removal of a fabric it holds.
type removeFabricFailStore struct {
	*fakeStore
}

func (s *removeFabricFailStore) RemoveFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	if _, err := s.GetFabric(ctx, fabricIndex); err != nil {
		return err
	}
	return errors.New("injected RemoveFabric I/O failure")
}

// RemoveFabric answers InvalidFabricIndex only for a fabric the store does
// not hold; a store failure on a fabric it holds is the command's FAILURE.
func TestRemoveFabricStoreFailureIsFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &removeFabricFailStore{fakeStore: newFakeStore()}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddFabric(ctx, mstore.FabricRecord{FabricID: 1, RootPublicKey: []byte{4, 1}}); err != nil {
		t.Fatal(err)
	}
	resp, err := oc.MatterInvoke(fabricCtx(1), 0x0A, opcredsdef.RemoveFabricRequest{FabricIndex: 1})
	if got := specserver.StatusOf(err); got != contract.StatusFailure {
		t.Errorf("RemoveFabric over a failing store = %#v, %v (status %v), want FAILURE", resp, err, got)
	}
	resp, err = oc.MatterInvoke(fabricCtx(1), 0x0A, opcredsdef.RemoveFabricRequest{FabricIndex: 9})
	if noc, ok := nocAnswerOf(resp); err != nil || !ok || noc.StatusCode != opcredsdef.NodeOperationalCertStatusInvalidFabricIndex {
		t.Errorf("RemoveFabric of an unknown index = %#v, %v, want NOCResponse InvalidFabricIndex", resp, err)
	}
}

// A CSRRequest whose CSR build fails leaves no key pair behind it: the
// pair it drew goes with the failure.
func TestCSRBuildFailureDropsTheDrawnKeyPair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	oc.FailCSRBuild(errors.New("injected random-source failure"))
	if _, err := oc.MatterInvoke(sessionChallengeCtx(ctx), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}); specserver.StatusOf(err) != contract.StatusFailure {
		t.Fatalf("CSRRequest with a failing CSR build = %v, want FAILURE", err)
	}
	if oc.CSRKeyPending() {
		t.Error("the fail-safe context holds a key pair no CSR was issued for")
	}
}

// The fail-safe's rollback removes a pending AddNOC row whatever fabric the
// expiry names — 0 included, as for an AddNOC the expiry overtook before
// it re-stamped the fail-safe.
func TestFailSafeExpiryRollsBackThePendingRowWhateverFabricItNames(t *testing.T) {
	t.Parallel()
	for _, named := range []uint8{0, 1, 7} {
		ctx := context.Background()
		st := newFakeStore()
		oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
		if err != nil {
			t.Fatal(err)
		}
		idx, err := st.AddFabric(ctx, mstore.FabricRecord{FabricID: 2, RootPublicKey: []byte{4, 2}, Pending: mstore.FabricPendingAdd})
		if err != nil {
			t.Fatal(err)
		}
		oc.OnFailSafeExpiry(ctx, datatype.FabricIndex(named))
		if _, err := st.GetFabric(ctx, idx); !errors.Is(err, mstore.ErrFabricNotFound) {
			t.Errorf("expiry naming fabric %d: the pending row %d stays (%v)", named, idx, err)
		}
	}
}
