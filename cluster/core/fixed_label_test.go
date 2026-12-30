// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/im"
)

// TestParityMatterJS_FixedLabel holds the FixedLabel server to the
// conformance of its generated definition (spectest.CheckServer) and
// checks that LabelList reads as given, cannot be written, and survives
// the caller changing its slice.
func TestParityMatterJS_FixedLabel(t *testing.T) {
	t.Parallel()
	labels := []fixedlabeldef.LabelStruct{{Label: "room", Value: "kitchen"}, {Label: "orientation", Value: "north"}}
	srv, err := NewFixedLabel(FixedLabelConfig{Version: versiontest.Profile(), Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, fixedlabeldef.Definition(versiontest.Profile()), 0)
	want := slices.Clone(labels)
	labels[0].Value = "changed"
	got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), fixedlabeldef.AttrLabelList)
	if l, isList := got.(spec.List[fixedlabeldef.LabelStruct]); !ok || !isList || !slices.Equal(l, want) {
		t.Errorf("LabelList %#v", got)
	}
	_, err = srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), fixedlabeldef.AttrLabelList, spec.List[fixedlabeldef.LabelStruct]{})
	var sce im.StatusCodeError
	if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedWrite {
		t.Errorf("write LabelList: %v", err)
	}
	if empty, err := NewFixedLabel(FixedLabelConfig{Version: versiontest.Profile()}); err != nil || len(empty.MatterDescribe().Attributes) != 1 {
		t.Errorf("no labels: %v", err)
	}
	// LabelStruct's Label and Value are "max 16".
	for _, l := range []fixedlabeldef.LabelStruct{{Label: "seventeen-chars-x"}, {Value: "seventeen-chars-x"}} {
		if _, err := NewFixedLabel(FixedLabelConfig{Version: versiontest.Profile(), Labels: []fixedlabeldef.LabelStruct{l}}); !errors.Is(err, specserver.ErrInvalidValue) {
			t.Errorf("label %+v: %v", l, err)
		}
	}
	if _, err := NewFixedLabel(FixedLabelConfig{Version: versiontest.Profile(), Labels: []fixedlabeldef.LabelStruct{{Label: "sixteen-chars-xx", Value: "sixteen-chars-xx"}}}); err != nil {
		t.Errorf("16 characters: %v", err)
	}
}
