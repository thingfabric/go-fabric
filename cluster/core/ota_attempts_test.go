// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
)

// TestOTAUpdateAttemptsRemovedConsent: a removed consent takes the apply right of
// the offer, so an apply under the offer's token is refused afterwards,
// while an attempt already Applying is still allowed, as the request was
// resent.
func TestOTAUpdateAttemptsRemovedConsent(t *testing.T) {
	t.Parallel()
	peer := OTAPeer{FabricIndex: 1, NodeID: 7}
	token := []byte{0x01, 0x02, 0x03, 0x04}
	offered := func(t *testing.T) (*OTAUpdateAttempts, *OTAUpdateAttempt) {
		t.Helper()
		s := NewOTAUpdateAttempts(OTAUpdateAttemptsConfig{Clock: clocktest.New(time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC))})
		a := s.Begin(peer)
		if !s.OfferUpdate(a, token, 2) {
			t.Fatal("no offer")
		}
		if !a.ApplyAllowed() {
			t.Fatal("an offer allows the apply")
		}
		return s, a
	}

	t.Run("refuses the apply of an offer whose apply right was taken", func(t *testing.T) {
		t.Parallel()
		s, a := offered(t)
		s.RemoveConsent(peer, 2, false)
		if a.ApplyAllowed() {
			t.Fatal("the apply right outlived the consent")
		}
		if got := s.ApplyUpdate(peer, token, 2, 0); got != (OTAApply{Attempt: a, Previous: OTAUpdateQuerying}) {
			t.Fatalf("ApplyUpdate = %+v, want the offer's attempt, refused", got)
		}
		if a.Ended() {
			t.Fatal("the removal ended an attempt with an offer")
		}
	})

	t.Run("still allows the resent apply of an attempt already applying", func(t *testing.T) {
		t.Parallel()
		s, a := offered(t)
		s.ReportStatus(a, OTAUpdateApplying)
		s.RemoveConsent(peer, 2, false)
		if got := s.ApplyUpdate(peer, token, 2, 0); got != (OTAApply{Allowed: true, Attempt: a, Previous: OTAUpdateApplying}) {
			t.Fatalf("ApplyUpdate = %+v, want the attempt, allowed", got)
		}
	})
}
