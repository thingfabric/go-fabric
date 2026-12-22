// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/node"
)

// TestBasicInformationProductAppearance: BasicInformation.ProductAppearance
// is served by the root BasicInformation; nil serves none, and a value
// outside the enums fails Validate.
func TestBasicInformationProductAppearance(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "plain.db")))
	if _, ok := newNode(t, cfg).Root().BasicInformation.MatterRead(ctx, basicdef.AttrProductAppearance); ok {
		t.Error("nil ProductAppearance served")
	}

	want := basicdef.ProductAppearanceStruct{Finish: basicdef.ProductFinishSatin, PrimaryColor: spec.ValueOf(basicdef.ColorWhite)}
	cfg = minimalConfig(openDB(t, filepath.Join(t.TempDir(), "pa.db")))
	cfg.BasicInformation.ProductAppearance = &want
	got, ok := newNode(t, cfg).Root().BasicInformation.MatterRead(ctx, basicdef.AttrProductAppearance)
	if pa, isPA := got.(basicdef.ProductAppearanceStruct); !ok || !isPA || pa != want {
		t.Errorf("ProductAppearance %#v (%v), want %#v", got, ok, want)
	}

	bad := basicdef.ProductAppearanceStruct{Finish: 200, PrimaryColor: spec.ValueOf(basicdef.ColorWhite)}
	cfg.BasicInformation.ProductAppearance = &bad
	if err := cfg.Validate(); !errors.Is(err, node.ErrInvalidConfig) {
		t.Errorf("Finish 200: Validate %v, want ErrInvalidConfig", err)
	}
}
