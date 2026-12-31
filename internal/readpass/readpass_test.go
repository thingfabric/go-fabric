// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package readpass_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/aclrule"
	"thingfabric.dev/go-fabric/internal/readpass"
)

func node(id datatype.NodeID, cats ...uint32) contract.Subject {
	return contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: id, CATs: cats}
}

// TestAPassAnswersForItsSubjectAlone: what was judged for one subject is asked
// for by no other, and one read has one pass for a subject.
func TestAPassAnswersForItsSubjectAlone(t *testing.T) {
	t.Parallel()
	ctx, pass := readpass.Begin(t.Context(), node(1, 0x00010001))
	if again, same := readpass.Begin(ctx, node(1, 0x00010001)); same != pass || again != ctx {
		t.Error("a second pass for the subject")
	}
	other := node(1, 0x00010001)
	other.Fabric = 2
	group := node(1, 0x00010001)
	group.AuthMode = datatype.AuthModeGroup
	for name, s := range map[string]contract.Subject{
		"another node": node(2, 0x00010001), "another tag": node(1, 0x00010002), "another fabric": other, "another mode": group,
	} {
		if readpass.Of(ctx, s) != nil {
			t.Errorf("%s is answered by the pass", name)
		}
		if _, p := readpass.Begin(ctx, s); p == pass {
			t.Errorf("%s shares the pass", name)
		}
	}
}

// TestAViewAsksOnceUntilRenewed: the entries are listed once and a location is
// judged once, an error included, until the pass is renewed.
func TestAViewAsksOnceUntilRenewed(t *testing.T) {
	t.Parallel()
	_, pass := readpass.Begin(t.Context(), node(1))
	failed := errors.New("no entries")
	lists, judged := 0, 0
	list := func() ([]contract.ACLEntry, error) { lists++; return nil, failed }
	judge := func() aclrule.Privileges { judged++; var none aclrule.Privileges; return none }
	for round := 1; round <= 2; round++ {
		for range 3 {
			if _, err := pass.View().Entries(list); !errors.Is(err, failed) {
				t.Errorf("entries: %v", err)
			}
			pass.View().Granted(1, 6, judge)
			pass.View().Granted(2, 6, judge)
		}
		if lists != round || judged != 2*round {
			t.Errorf("round %d: %d listings, %d judgements", round, lists, judged)
		}
		pass.Renew()
	}
}

// TestNoPassRemembersNothing: without a pass every check asks.
func TestNoPassRemembersNothing(t *testing.T) {
	t.Parallel()
	var pass *readpass.Pass
	pass.Renew()
	asked := 0
	for range 2 {
		_, _ = pass.View().Entries(func() ([]contract.ACLEntry, error) { asked++; return nil, nil })
		pass.View().Granted(1, 6, func() aclrule.Privileges { asked++; var none aclrule.Privileges; return none })
	}
	if asked != 4 {
		t.Errorf("asked %d times, want 4", asked)
	}
}

// TestHeld: only the function stamped on the context says what is held.
func TestHeld(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if readpass.Held(ctx, 1, 6, 7) {
		t.Error("held without a function")
	}
	ctx = readpass.WithHeld(ctx, func(_ datatype.EndpointNumber, _ datatype.ClusterID, v datatype.DataVersion) bool { return v == 7 })
	if !readpass.Held(ctx, 1, 6, 7) || readpass.Held(ctx, 1, 6, 8) {
		t.Error("the function's answer was not taken")
	}
	if readpass.Held(readpass.WithHeld(ctx, nil), 1, 6, 7) {
		t.Error("held after a nil function")
	}
}
