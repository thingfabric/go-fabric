// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// The joint commissioning's owner: a port of connectedhomeip
// src/app/clusters/joint-fabric-administrator-server/tests/TestJCMAttemptOwner.cpp
// at 043d5633 (14 TEST), by meaning, and the same rules through the
// commands and the fail-safe.
package jointfabric

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/client/jcm"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// TestJCMAttemptOwner runs chip's cases, each named, as steps on one owner:
// what a step answers and who owns the attempt after it.
func TestJCMAttemptOwner(t *testing.T) {
	const jcmFabric, other datatype.FabricIndex = 1, 2
	type step struct {
		name  string
		do    func(*jcmAttempt) bool
		want  bool
		owner datatype.FabricIndex
	}
	begin := func(f datatype.FabricIndex) step {
		return step{"begin", func(o *jcmAttempt) bool { o.begin(f); return true }, true, f}
	}
	end := func(f datatype.FabricIndex, want bool, owner datatype.FabricIndex) step {
		return step{"end", func(o *jcmAttempt) bool { return o.end(f) }, want, owner}
	}
	open := func(f datatype.FabricIndex, want bool, owner datatype.FabricIndex) step {
		return step{"open", func(o *jcmAttempt) bool { return o.open(f) }, want, owner}
	}
	failed := func(f datatype.FabricIndex, armed, want bool, owner datatype.FabricIndex) step {
		return step{"verificationFailed", func(o *jcmAttempt) bool { return o.verificationFailed(f, armed) }, want, owner}
	}
	giveWay := func(armed, verifying, want bool, owner datatype.FabricIndex) step {
		return step{"giveWay", func(o *jcmAttempt) bool { return o.giveWay(armed, verifying) }, want, owner}
	}
	for name, steps := range map[string][]step{
		"NoAttemptIgnoresExpiry (:30)":                {end(jcmFabric, false, 0)},
		"ExpiryOnOwningFabricAbortsAttempt (:37)":     {begin(jcmFabric), end(jcmFabric, true, 0), end(jcmFabric, false, 0)},
		"ExpiryOnOtherFabricIsIgnored (:47)":          {begin(jcmFabric), end(other, false, jcmFabric)},
		"LaterExpiryAfterSuccessfulCompletion (:55)":  {begin(jcmFabric), end(other, false, jcmFabric), end(jcmFabric, true, 0), end(jcmFabric, false, 0)},
		"NewAttemptAfterCompletionIsTracked (:72)":    {begin(jcmFabric), end(jcmFabric, true, 0), begin(other), end(jcmFabric, false, other), end(other, true, 0)},
		"OtherFabricCannotTakeOverActiveAttempt(:83)": {open(jcmFabric, true, 0), begin(jcmFabric), open(other, false, jcmFabric), open(jcmFabric, true, jcmFabric), end(jcmFabric, true, 0), open(other, true, 0)},
		"FailedFreshAnnounceReleasesOwner (:98, 109)": {begin(jcmFabric), failed(jcmFabric, false, true, 0), open(other, true, 0), end(jcmFabric, false, 0)},
		"FailedRepeatAnnounceKeepsOwner (:119)":       {begin(jcmFabric), begin(jcmFabric), failed(jcmFabric, true, false, jcmFabric), open(other, false, jcmFabric), end(jcmFabric, true, 0)},
		"OwnerWithoutFailSafeIsStale (:135)":          {begin(jcmFabric), open(other, false, jcmFabric), giveWay(false, false, true, 0), open(other, true, 0), begin(other), end(jcmFabric, false, other)},
		"OwnerWithArmedFailSafeIsNotStale (:150)":     {begin(jcmFabric), giveWay(true, false, false, jcmFabric), open(other, false, jcmFabric)},
		"OwnerWithVerificationRunning (:161)":         {begin(jcmFabric), giveWay(false, true, false, jcmFabric)},
		"NoOwnerIsNeverStale (:170)":                  {giveWay(false, false, false, 0)},
		"FailedVerificationFromNonOwner (:177)":       {begin(jcmFabric), failed(other, false, false, jcmFabric)},
	} {
		t.Run(name, func(t *testing.T) {
			var o jcmAttempt
			for i, s := range steps {
				if got := s.do(&o); got != s.want || o.fabric != s.owner || o.running != (s.owner != 0) {
					t.Fatalf("step %d, %s = %v with owner %+v, want %v with %d", i, s.name, got, o, s.want, s.owner)
				}
			}
		})
	}
}

// secondFabric is the fixture's node on a second fabric, index 4, whose
// commissioner reach is r4; fabric 3 keeps the fixture's.
func secondFabric(t *testing.T, fx *adminFixture) *jfFabric {
	t.Helper()
	f4 := newJFFabric(t, 4, adminCAT)
	fx.a.AttachNode(&fakeFabrics{fabrics: []store.FabricRecord{fx.f.record(), f4.record()}, ids: map[uint8]store.IdentityRecord{
		3: {FabricIndex: 3, NOC: fx.f.noc, ICAC: fx.f.icac}, 4: {FabricIndex: 4, NOC: f4.noc, ICAC: f4.icac},
	}}, fx.window)
	return f4
}

func announceOn(fx *adminFixture, fabric datatype.FabricIndex, endpoint datatype.EndpointNumber) error {
	_, err := fx.a.MatterInvoke(caseCtx(context.Background(), fabric), AdministratorCmdAnnounce, announce(endpoint))
	return err
}

// TestAnnounceLeavesAnotherFabricsAttempt: while fabric 3 is between its
// announcement and its AddICAC, fabric 4's announcement answers BUSY and its
// expiry changes nothing: fabric 3's ICACCSRRequest still passes.
func TestAnnounceLeavesAnotherFabricsAttempt(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	secondFabric(t, fx)
	mustOK(t, fx.a.SetAttributes(t.Context(), specbase.Values{jfadef.AttrAdministratorFabricIndex: datatype.FabricIndex(3)}))
	mustOK(t, announceOn(fx, 3, 1))
	fx.arm(true) // for fabric 3
	if err := announceOn(fx, 4, 2); statusOf(err) != contract.StatusBusy {
		t.Errorf("fabric 4's announcement = %v, want BUSY", err)
	}
	fx.a.OnFailSafeExpired(t.Context(), 4)
	if fx.a.VIDVerifiedFabric() != 3 || fx.a.PeerAdministratorEndpoint() != 1 {
		t.Errorf("fabric 3's attempt lost its state: VID %d, endpoint %d", fx.a.VIDVerifiedFabric(), fx.a.PeerAdministratorEndpoint())
	}
	if _, err := fx.a.MatterInvoke(caseCtx(t.Context(), 3), jfadef.CmdIcaccsrRequest, nil); err != nil {
		t.Errorf("fabric 3's ICACCSRRequest = %v", err)
	}
	fx.arm(false)
	fx.a.OnFailSafeExpired(t.Context(), 3)
	if fx.a.VIDVerifiedFabric() != 0 || fx.a.PeerAdministratorEndpoint() != jcm.InvalidEndpointID {
		t.Errorf("the expiry kept VID %d, endpoint %d", fx.a.VIDVerifiedFabric(), fx.a.PeerAdministratorEndpoint())
	}
}

// TestAnnounceTakesOverAStaleAttempt: fabric 3 announced and armed no
// fail-safe; fabric 4's announcement ends its attempt first — also one that is
// refused afterwards.
func TestAnnounceTakesOverAStaleAttempt(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	secondFabric(t, fx)
	mustOK(t, announceOn(fx, 3, 1))
	if err := announceOn(fx, 4, jcm.InvalidEndpointID); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("fabric 4's announcement = %v, want CONSTRAINT_ERROR", err)
	}
	if fx.a.VIDVerifiedFabric() != 0 || fx.a.PeerAdministratorEndpoint() != jcm.InvalidEndpointID {
		t.Errorf("the stale attempt's VID %d, endpoint %d stay", fx.a.VIDVerifiedFabric(), fx.a.PeerAdministratorEndpoint())
	}
	mustOK(t, announceOn(fx, 3, 1)) // no attempt is left behind
}

// TestAnnounceAfterACompletedCommissioning: CommissioningComplete on the
// announcing fabric ends the attempt and keeps its state; from then on an
// announcement of any fabric is INVALID_IN_STATE, until the joined fabric
// leaves the node.
func TestAnnounceAfterACompletedCommissioning(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	secondFabric(t, fx)
	mustOK(t, announceOn(fx, 3, 1))
	fx.arm(true)
	fx.a.OnCommissioningComplete(t.Context(), 4)
	fx.a.OnCommissioningComplete(t.Context(), 3)
	fx.arm(false)
	fx.a.OnFailSafeExpired(t.Context(), 3) // a later fail-safe of the fabric
	for _, f := range []datatype.FabricIndex{3, 4} {
		if err := announceOn(fx, f, 2); statusOf(err) != contract.StatusInvalidInState {
			t.Errorf("fabric %d's announcement = %v, want INVALID_IN_STATE", f, err)
		}
	}
	if fx.a.VIDVerifiedFabric() != 3 || fx.a.PeerAdministratorEndpoint() != 1 {
		t.Errorf("the completed attempt lost its state: VID %d, endpoint %d", fx.a.VIDVerifiedFabric(), fx.a.PeerAdministratorEndpoint())
	}
	if held := fx.a.MatterHeldFabrics(); !slices.Contains(held, 3) {
		t.Errorf("MatterHeldFabrics = %v, want the joined fabric", held)
	}
	mustOK(t, fx.a.MatterDropFabric(t.Context(), 3))
	if err := announceOn(fx, 4, 2); statusOf(err) == contract.StatusInvalidInState {
		t.Errorf("fabric 4's announcement after fabric 3 left = %v", err)
	}
}

// TestFailedRepeatAnnounceKeepsTheAttempt: under the armed fail-safe a
// repeated announcement that fails does not end the attempt; without one it
// does, and another fabric may begin.
func TestFailedRepeatAnnounceKeepsTheAttempt(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	secondFabric(t, fx)
	good := fx.a.reach
	mustOK(t, announceOn(fx, 3, 1))
	fx.arm(true)
	fx.a.reach = &fakeReach{f: fx.f, adminIndex: 3, null: true}
	if err := announceOn(fx, 3, 1); statusOf(err) != contract.StatusFailure {
		t.Errorf("the repeat = %v, want FAILURE", err)
	}
	if err := announceOn(fx, 4, 2); statusOf(err) != contract.StatusBusy {
		t.Errorf("fabric 4's announcement = %v, want BUSY", err)
	}
	fx.arm(false)
	fx.a.OnFailSafeExpired(t.Context(), 3)
	if err := announceOn(fx, 3, 1); statusOf(err) != contract.StatusFailure {
		t.Errorf("a fresh failing announcement = %v, want FAILURE", err)
	}
	if fx.a.attempt.running {
		t.Error("the failed fresh announcement left an attempt")
	}
	fx.a.reach = good
	mustOK(t, announceOn(fx, 3, 1))
}

// TestReadAdminFabricsRejectsInvalidRootPublicKeyLength is the case of that
// name in tests/TestJCMCommissionee.cpp (:585) at 043d5633.
func TestReadAdminFabricsRejectsInvalidRootPublicKeyLength(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	for _, n := range []int{0, 1, 64} {
		f := *fx.f
		f.rootPub = make([]byte, n)
		c := fx.a.newCommissionee(3, 78)
		c.reach = &fakeReach{f: &f, adminIndex: 3}
		c.info.AdminFabricIndex = 3
		if err := c.readAdminFabrics(t.Context()); err == nil || c.info.RootPublicKey != nil {
			t.Errorf("a key of %d bytes: %v, stored %x", n, err, c.info.RootPublicKey)
		}
	}
}
