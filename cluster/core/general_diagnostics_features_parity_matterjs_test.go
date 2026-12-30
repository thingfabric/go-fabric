// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/general-diagnostics/GeneralDiagnosticsFeaturesTest.ts
// at 2fc8945be: a GeneralDiagnostics server with a feature selection of its
// own, and the DataModelTest feature held against the node's
// maxPathsPerInvoke (GeneralDiagnosticsServer.ts:52-53 the default
// selection, #assertDataModelTest :186-204, run from #online :415). The
// file's first case ("lets a subclass of a derived type override the
// extension methods and call super",
// GeneralDiagnosticsFeaturesTest.ts:34-66) is a TypeScript type-level check
// and has no Go form.
//
// matter.js builds a MockServerNode whose root carries
// GeneralDiagnosticsServer.with() and a basicInformation.maxPathsPerInvoke,
// and starts it. The port builds the server in its package with
// core.NewGeneralDiagnostics and its Features and runs the check the node
// start runs in matter.js, CheckDataModelTest, with the limit the root's
// BasicInformation advertises; the same check at the start of a node
// (node.Config.GeneralDiagnosticsFeatures, Limits.MaxPathsPerInvoke) is
// node:TestStartChecksDataModelTest. A failed start is the check's error;
// the advisory is an INFO record on the logger the check is given.
package core_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/im"
)

// maxPathsOf is the MaxPathsPerInvoke a BasicInformation server built with
// limit advertises: matter.js's basicInformation state, its default
// (limit 0) DEFAULT_MAX_PATHS_PER_INVOKE.
func maxPathsOf(t *testing.T, limit uint16) uint16 {
	t.Helper()
	cfg := validBasicInfoConfig()
	cfg.MaxPathsPerInvoke = limit
	b, err := core.NewBasicInformation(cfg)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0016) // MaxPathsPerInvoke
	n, ok := v.(uint16)
	if !ok {
		t.Fatalf("MaxPathsPerInvoke = %T", v)
	}
	return n
}

// countAdvisories is countAdvisories (GeneralDiagnosticsFeaturesTest.ts:13-31):
// the default server (DataModelTest selected) started against limit, and
// the INFO lines that call the feature optional.
func countAdvisories(t *testing.T, limit uint16) int {
	t.Helper()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	if err := g.CheckDataModelTest(maxPathsOf(t, limit), logger); err != nil {
		t.Fatalf("the default selection refused: %v", err)
	}
	return strings.Count(buf.String(), "data_model_test_optional")
}

// TestGeneralDiagnosticsFeatures ports the five cases of
// "GeneralDiagnosticsServer features".
func TestGeneralDiagnosticsFeatures(t *testing.T) {
	t.Parallel()

	// GeneralDiagnosticsFeaturesTest.ts:68-78 — matter.js reads totalOperationalHours through the type
	// without features; the Go server without DMTEST serves it, 0, and
	// FeatureMap and the command lists drop the feature's PayloadTest pair.
	t.Run("constructs with a feature selection of its own", func(t *testing.T) {
		t.Parallel()
		g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Features: &core.GeneralDiagnosticsFeatures{}}))
		if err := g.CheckDataModelTest(maxPathsOf(t, 1), nil); err != nil {
			t.Fatalf("start with maxPathsPerInvoke 1: %v", err)
		}
		if v, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003); v != uint32(0) { // TotalOperationalHours
			t.Errorf("TotalOperationalHours = %v, want 0", v)
		}
		if v, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); v != uint32(0) {
			t.Errorf("FeatureMap = %v, want 0", v)
		}
		if slices.Contains(g.MatterDescribe().AcceptedCommands, 0x03) || slices.Contains(g.MatterDescribe().GeneratedCommands, 0x04) {
			t.Errorf("PayloadTestRequest/Response listed without DataModelTest: %v / %v", g.MatterDescribe().AcceptedCommands, g.MatterDescribe().GeneratedCommands)
		}
		if _, err := g.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), 0x03, nil); !errors.Is(err, im.ErrUnsupportedCommand) {
			t.Errorf("PayloadTestRequest without DataModelTest: %v, want UNSUPPORTED_COMMAND", err)
		}
	})

	// GeneralDiagnosticsFeaturesTest.ts:80-95 — the default limit (10) without DataModelTest fails the start.
	t.Run("rejects a node that accepts several paths per invoke without DataModelTest", func(t *testing.T) {
		t.Parallel()
		g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Features: &core.GeneralDiagnosticsFeatures{}}))
		err := g.CheckDataModelTest(maxPathsOf(t, 0), nil)
		if err == nil || !strings.Contains(err.Error(), "maxPathsPerInvoke of 10 needs DataModelTest") {
			t.Errorf("CheckDataModelTest = %v, want the mandatory-feature error for 10", err)
		}
	})

	// GeneralDiagnosticsFeaturesTest.ts:97-103
	t.Run("accepts a node that accepts one path per invoke without DataModelTest", func(t *testing.T) {
		t.Parallel()
		g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Features: &core.GeneralDiagnosticsFeatures{}}))
		if err := g.CheckDataModelTest(maxPathsOf(t, 1), nil); err != nil {
			t.Errorf("CheckDataModelTest(1) = %v, want nil", err)
		}
	})

	// GeneralDiagnosticsFeaturesTest.ts:105-107
	t.Run("advises disabling DataModelTest when only one path per invoke is accepted", func(t *testing.T) {
		t.Parallel()
		if n := countAdvisories(t, 1); n != 1 {
			t.Errorf("advisories = %d, want 1", n)
		}
	})

	// GeneralDiagnosticsFeaturesTest.ts:109-112
	t.Run("stays silent when more than one path per invoke is accepted", func(t *testing.T) {
		t.Parallel()
		if n := countAdvisories(t, 0); n != 0 {
			t.Errorf("advisories at the default limit = %d, want 0", n)
		}
		if n := countAdvisories(t, 3); n != 0 {
			t.Errorf("advisories at 3 = %d, want 0", n)
		}
	})
}
