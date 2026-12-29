// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/im"
)

// statusOf is the IM status an error carries; 0xFF for none.
func statusOf(err error) contract.Status {
	var sce im.StatusCodeError
	if errors.As(err, &sce) {
		return sce.MatterStatusCode()
	}
	return 0xFF
}

// TestParityMatterJS_UserLabel holds UserLabel to its generated definition
// and to matter.js UserLabelServer.ts: a LabelList longer than maxLabels
// (default 255) is RESOURCE_EXHAUSTED, a label over "max 16" is
// CONSTRAINT_ERROR (chip UserLabelCluster.cpp:47-51), an accepted list is
// handed to the host and stored, a refused one is neither.
func TestParityMatterJS_UserLabel(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var persisted [][]userlabeldef.LabelStruct
	initial := []userlabeldef.LabelStruct{{Label: "room", Value: "hall"}}
	srv, err := NewUserLabel(UserLabelConfig{
		Version: versiontest.Profile(),
		Labels:  initial,
		OnWrite: func(_ context.Context, l []userlabeldef.LabelStruct) error {
			persisted = append(persisted, l)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, userlabeldef.Definition(versiontest.Profile()), 0)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), userlabeldef.AttrLabelList); !slices.Equal(v.(spec.List[userlabeldef.LabelStruct]), initial) {
		t.Errorf("initial LabelList %v", v)
	}

	labels := func(n int) spec.List[userlabeldef.LabelStruct] {
		l := make(spec.List[userlabeldef.LabelStruct], n)
		for i := range l {
			l[i] = userlabeldef.LabelStruct{Label: "k", Value: "v"}
		}
		return l
	}
	if _, err := srv.MatterWrite(ctx, userlabeldef.AttrLabelList, labels(DefaultUserLabelMaxLabels)); err != nil {
		t.Fatalf("255 labels: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, userlabeldef.AttrLabelList, labels(DefaultUserLabelMaxLabels+1)); statusOf(err) != contract.StatusResourceExhausted {
		t.Errorf("256 labels: %v, want RESOURCE_EXHAUSTED", err)
	}
	for _, l := range []userlabeldef.LabelStruct{{Label: "seventeen-chars-x"}, {Value: "seventeen-chars-x"}} {
		if _, err := srv.MatterWrite(ctx, userlabeldef.AttrLabelList, spec.List[userlabeldef.LabelStruct]{l}); statusOf(err) != contract.StatusConstraintError {
			t.Errorf("label %+v: %v, want CONSTRAINT_ERROR", l, err)
		}
	}
	if _, err := srv.MatterWrite(ctx, userlabeldef.AttrLabelList, []userlabeldef.LabelStruct{}); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("plain slice: %v, want CONSTRAINT_ERROR", err)
	}
	if len(persisted) != 1 || len(persisted[0]) != DefaultUserLabelMaxLabels {
		t.Errorf("persisted %d writes", len(persisted))
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), userlabeldef.AttrLabelList); len(v.(spec.List[userlabeldef.LabelStruct])) != DefaultUserLabelMaxLabels {
		t.Error("a refused write changed LabelList")
	}

	// A host-set limit, and a host that refuses the write.
	small, err := NewUserLabel(UserLabelConfig{Version: versiontest.Profile(), MaxLabels: 4, OnWrite: func(context.Context, []userlabeldef.LabelStruct) error {
		return errors.New("disk full")
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := small.MatterWrite(ctx, userlabeldef.AttrLabelList, labels(5)); statusOf(err) != contract.StatusResourceExhausted {
		t.Errorf("5 of 4: %v", err)
	}
	if _, err := small.MatterWrite(ctx, userlabeldef.AttrLabelList, labels(4)); err == nil {
		t.Error("the host's refusal was not answered")
	}
	if v, _ := small.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), userlabeldef.AttrLabelList); len(v.(spec.List[userlabeldef.LabelStruct])) != 0 {
		t.Error("a host-refused write was stored")
	}
	if _, err := NewUserLabel(UserLabelConfig{Version: versiontest.Profile(), MaxLabels: 1, Labels: labels(2)}); !errors.Is(err, ErrUserLabelConfig) {
		t.Errorf("initial labels over the limit: %v", err)
	}
	if _, err := NewUserLabel(UserLabelConfig{Version: versiontest.Profile(), Labels: []userlabeldef.LabelStruct{{Label: "seventeen-chars-x"}}}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("initial label over max 16: %v", err)
	}
}
