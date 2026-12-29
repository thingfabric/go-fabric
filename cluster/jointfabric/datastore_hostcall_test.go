// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// subjectStore is a memStore that records whether a save's context
// carried an accessing subject.
type subjectStore struct {
	memStore
	sawSubject bool
}

func (s *subjectStore) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	if contract.SubjectOf(ctx).IsInternal() {
		s.sawSubject = true
	}
	return s.memStore.SetSetting(ctx, key, value)
}

// TestDatastoreSetterEntersTheHostsContext: a Datastore operation enters
// its context like every host setter (internal/hostcall.Enter) — a
// context a host hands back from a request's observer reaches the save
// without that request's module values, the accessing subject among
// them.
func TestDatastoreSetterEntersTheHostsContext(t *testing.T) {
	st := &subjectStore{}
	d, err := NewDatastore(t.Context(), DatastoreConfig{Version: versiontest.Profile(), Store: st, Key: "ep"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	if err := d.AddPendingNode(ctx, 0x10, "lamp"); err != nil {
		t.Fatal(err)
	}
	if len(st.m) == 0 {
		t.Fatal("the operation saved nothing")
	}
	if st.sawSubject {
		t.Error("the save saw the request's accessing subject")
	}
}
