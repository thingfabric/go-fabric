// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package filter_test

import (
	"context"
	"errors"
	"testing"

	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

func ptrOf[T any](v T) *T { return &v }

// TestTypedFilterServer drives the self-held filter server through its
// typed server: Set stores and reports the state, the configuration's
// attributes are fixed, a host handler replaces ResetCondition, the
// cluster defines no event, and OnWrite vetoes a LastChangedTime write
// before the writer sees it.
func TestTypedFilterServer(t *testing.T) {
	t.Parallel()
	h := &host{}
	srv := full(t, h)
	s := wrapseam.Wrap[hepa.Server](srv)
	var changed [][]datatype.AttributeID
	defer s.OnChanged(func(_ context.Context, _ hepa.State, change contract.Change) {
		ids := change.Attributes
		changed = append(changed, ids)
	})()

	if err := s.Set(context.Background(), hepa.Patch{Condition: ptrOf(uint8(20)), ChangeIndication: ptrOf(hepa.ChangeIndicationCritical)}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.Condition != 20 || st.ChangeIndication != hepa.ChangeIndicationCritical || srv.State().Condition != 20 {
		t.Errorf("state %+v", st)
	}
	if len(changed) != 1 {
		t.Errorf("changes %v", changed)
	}
	if err := s.Set(context.Background(), hepa.Patch{DegradationDirection: ptrOf(hepa.DegradationDirectionUp)}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("DegradationDirection: %v", err)
	}

	host := 0
	if err := s.HandleResetCondition(func(context.Context, hepa.ResetConditionRequest) (struct{}, error) {
		host++
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.CmdResetCondition, nil); err != nil || host != 1 || h.resets != 0 {
		t.Errorf("host ResetCondition: %v, host %d, resetter %d", err, host, h.resets)
	}
	if err := srv.Emit(context.Background(), 1, 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event the cluster does not define: %v", err)
	}

	refusal := errors.New("not now")
	if err := s.OnWrite(func(context.Context, hepa.State, datatype.AttributeID) error { return refusal }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime, uint64(1000)); !errors.Is(err, refusal) || len(h.written) != 0 {
		t.Errorf("a vetoed write: %v, writer saw %v", err, h.written)
	}
}
