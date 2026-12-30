// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package cover_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/cover"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/datatype"
)

// TestWindowCoveringWriteCommitNamesConfigStatus: a Mode write names what
// it changed — Mode, and ConfigStatus when the Mode moved it — and the
// Mode in effect names nothing. Mirrors matter.js: a commit names a
// property only when its value differs (Datasource.ts:1692-1697, :1527 at
// 2fc8945be).
func TestWindowCoveringWriteCommitNamesConfigStatus(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift | wcdef.FeaturePositionAwareLift})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name string
		mode wcdef.ModeBitmap
		want []datatype.AttributeID
	}{
		{"MotorDirectionReversed moves ConfigStatus", wcdef.ModeMotorDirectionReversed, []datatype.AttributeID{wcdef.AttrConfigStatus, wcdef.AttrMode}},
		{"the Mode in effect", wcdef.ModeMotorDirectionReversed, nil},
		{"LedFeedback leaves ConfigStatus", wcdef.ModeMotorDirectionReversed | wcdef.ModeLedFeedback, []datatype.AttributeID{wcdef.AttrMode}},
	} {
		got, err := srv.MatterWrite(ctx, wcdef.AttrMode, uint64(step.mode))
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if !slices.Equal(got, step.want) {
			t.Errorf("%s: named %v, want %v", step.name, got, step.want)
		}
	}
}
