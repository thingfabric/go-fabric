// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"bytes"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// TestReportedAttributeCannotReachAnEntry (issue 36): a report of the peer
// reaches the store through the image's Save only, and the node's own
// entries are a key space of their own. A device reporting attribute 0 of
// cluster 0xFFFFFFFC on endpoint 0 — the v3 place of the onboarding code —
// and of 0xFFFFFFFE — the v3 place of the record — writes a cluster of
// the image; the stored code and record stay as they are, and a reload
// reads them back unchanged.
func TestReportedAttributeCannotReachAnEntry(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	n, _ := onboardingNode(t, st, 1)
	if _, err := n.SetOnboardingCode(manualOf(t, onbDiscriminator)); err != nil {
		t.Fatal(err)
	}
	code, err := st.LoadEntry(t.Context(), "n", entryOnboardingCode)
	if err != nil {
		t.Fatal(err)
	}
	record, err := st.LoadEntry(t.Context(), "n", entryRecord)
	if err != nil {
		t.Fatal(err)
	}
	for _, cluster := range []datatype.ClusterID{0xFFFF_FFFC, 0xFFFF_FFFE} {
		ApplyAsked(n, 0, cluster, uintNode(0xFF))
	}
	n.persist.flush()

	eps, err := st.Load(t.Context(), "n")
	if err != nil {
		t.Fatal(err)
	}
	inImage := 0
	for _, ep := range eps {
		for _, c := range ep.Clusters {
			if ep.Number == 0 && (c.ID == 0xFFFF_FFFC || c.ID == 0xFFFF_FFFE) {
				inImage++
			}
		}
	}
	if inImage != 2 {
		t.Fatalf("the reported clusters are not in the image: %d of 2", inImage)
	}
	if got, _ := st.LoadEntry(t.Context(), "n", entryOnboardingCode); !equalFields(got, code) {
		t.Fatal("a reported attribute changed the stored onboarding code")
	}
	if got, _ := st.LoadEntry(t.Context(), "n", entryRecord); !equalFields(got, record) {
		t.Fatal("a reported attribute changed the stored record")
	}
	again, _ := onboardingNode(t, st, 1)
	if got, ok := again.OnboardingCode(); !ok || got.Code.Reveal() != manualOf(t, onbDiscriminator) {
		t.Fatal("after a reload the stored code is gone or another")
	}
}

func equalFields(a, b map[uint32][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !bytes.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

// TestMemoryStoreEntryIsTheTruth: an entry written through a
// store.SecretSetting is refused through a store.Setting of its name, on a
// read and on a write; one name given as both kinds is refused; a nil key
// is refused; NodeIDs counts a node that holds entries only, and EraseNode
// removes them.
func TestMemoryStoreEntryIsTheTruth(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := &MemoryStore{}
	secret, plain := store.SecretSetting("x"), store.Setting("x")
	if err := st.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{secret: {0: {1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LoadEntry(ctx, "n", plain); !errors.Is(err, store.ErrSettingKind) {
		t.Fatalf("a secret entry read as a plain one: %v", err)
	}
	if err := st.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{plain: {0: {2}}}); !errors.Is(err, store.ErrSettingKind) {
		t.Fatalf("a plain write over a secret entry: %v", err)
	}
	if err := st.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{plain: {0: {2}}, secret: {0: {3}}}); !errors.Is(err, store.ErrSettingKind) {
		t.Fatalf("one name as both kinds: %v", err)
	}
	if got, err := st.LoadEntry(ctx, "n", secret); err != nil || !bytes.Equal(got[0], []byte{1}) {
		t.Fatalf("a refused write changed the entry: %v, %v", got, err)
	}
	if _, err := st.LoadEntry(ctx, "n", nil); err == nil {
		t.Fatal("a nil key read")
	}
	if ids, err := st.NodeIDs(ctx); err != nil || len(ids) != 1 || ids[0] != "n" {
		t.Fatalf("NodeIDs %v, %v", ids, err)
	}
	if err := st.EraseNode(ctx, "n"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.LoadEntry(ctx, "n", secret); err != nil || len(got) != 0 {
		t.Fatalf("erased, and the entry stays: %v, %v", got, err)
	}
}
