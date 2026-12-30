// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package cover_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	matterparity "thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/tlv"
)

// matterClusterEntry is a minimal schema entry used by the parity tests.
type matterClusterEntry struct {
	ID       uint32 `json:"id"`
	Name     string `json:"name"`
	Revision uint16 `json:"revision"`
}

type matterSchemaEnvelope struct {
	Clusters []matterClusterEntry `json:"clusters"`
}

func loadSchema(t *testing.T) *matterSchemaEnvelope {
	t.Helper()

	var s matterSchemaEnvelope
	if err := json.Unmarshal(matterparity.SchemaJSON(), &s); err != nil {
		t.Fatalf("unmarshal parity/schema.json: %v", err)
	}

	return &s
}

func clusterEntry(s *matterSchemaEnvelope, id uint32) (matterClusterEntry, bool) {
	for _, c := range s.Clusters {
		if c.ID == id {
			return c, true
		}
	}

	return matterClusterEntry{}, false
}

// TestParityMatterJS_WindowCoveringClusterRevision pins the WindowCovering
// cluster revision against matter.js HEAD.
func TestParityMatterJS_WindowCoveringClusterRevision(t *testing.T) {
	t.Parallel()

	schema := loadSchema(t)

	js, ok := clusterEntry(schema, uint32(wcdef.ClusterID))
	if !ok {
		t.Fatalf("matter.js schema has no cluster 0x%04X (WindowCovering)", wcdef.ClusterID)
	}

	if wcdef.Definition(versiontest.Profile()).Revision != js.Revision {
		t.Errorf("ClusterRevision = %d, want %d (matter.js HEAD for %s 0x%04X)",
			wcdef.Definition(versiontest.Profile()).Revision, js.Revision, js.Name, js.ID)
	}
}

// TestParityMatterJS_WindowCoveringAttrConstants verifies that the wire
// attribute-ID constants match the expected IDs from the Matter spec.
func TestParityMatterJS_WindowCoveringAttrConstants(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		got      uint32
		expected uint32
	}{
		{"Type", uint32(wcdef.AttrType), 0x0000},
		{"ConfigStatus", uint32(wcdef.AttrConfigStatus), 0x0007},
		{"CurrentPositionLiftPercentage", uint32(wcdef.AttrCurrentPositionLiftPercentage), 0x0008},
		{"OperationalStatus", uint32(wcdef.AttrOperationalStatus), 0x000A},
		{"TargetPositionLiftPercent100ths", uint32(wcdef.AttrTargetPositionLiftPercent100ths), 0x000B},
		{"EndProductType", uint32(wcdef.AttrEndProductType), 0x000D},
		{"CurrentPositionLiftPercent100ths", uint32(wcdef.AttrCurrentPositionLiftPercent100ths), 0x000E},
		{"Mode", uint32(wcdef.AttrMode), 0x0017},
		{"SafetyStatus", uint32(wcdef.AttrSafetyStatus), 0x001A},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			if c.got != c.expected {
				t.Errorf("wcdef.Attr%s = 0x%04X, want 0x%04X", c.name, c.got, c.expected)
			}
		})
	}
}

// TestParityMatterJS_WindowCoveringCmdConstants verifies that the wire
// command-ID constants are correct.
func TestParityMatterJS_WindowCoveringCmdConstants(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		got      uint32
		expected uint32
	}{
		{"UpOrOpen", uint32(wcdef.CmdUpOrOpen), 0x00},
		{"DownOrClose", uint32(wcdef.CmdDownOrClose), 0x01},
		{"StopMotion", uint32(wcdef.CmdStopMotion), 0x02},
		{"GoToLiftPercentage", uint32(wcdef.CmdGoToLiftPercentage), 0x05},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			if c.got != c.expected {
				t.Errorf("wcdef.Cmd%s = 0x%02X, want 0x%02X", c.name, c.got, c.expected)
			}
		})
	}
}

// TestWindowCoveringServer_ClusterID verifies the description's ID returns 0x0102.
func TestWindowCoveringServer_ClusterID(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	if got := srv.MatterDescribe().ID; got != wcdef.ClusterID {
		t.Errorf("description ID = 0x%04X, want 0x%04X", got, wcdef.ClusterID)
	}
}

// TestWindowCoveringServer_MandatoryAttributeRead verifies that all
// mandatory WindowCovering attributes return (value, true).
func TestWindowCoveringServer_MandatoryAttributeRead(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{
		Version:                      versiontest.Profile(),
		Type:                         0,
		EndProductType:               0,
		Features:                     0x05, // LF | PA_LF
		InitialPositionPercent100ths: 5000,
	}))

	mandatory := []datatype.AttributeID{
		wcdef.AttrType,
		wcdef.AttrConfigStatus,
		wcdef.AttrOperationalStatus,
		wcdef.AttrTargetPositionLiftPercent100ths,
		wcdef.AttrCurrentPositionLiftPercent100ths,
		wcdef.AttrEndProductType,
		wcdef.AttrMode,
	}

	for _, id := range mandatory {
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
		if !ok {
			t.Errorf("MatterRead(0x%04X) ok = false, want true", id)
		}

		if v == nil {
			t.Errorf("MatterRead(0x%04X) value = nil, want non-nil", id)
		}
	}
}

// TestWindowCoveringServer_InitialPosition verifies that the configured
// initial position is returned for both current and target attrs.
func TestWindowCoveringServer_InitialPosition(t *testing.T) {
	t.Parallel()

	const initial uint16 = 7500
	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), InitialPositionPercent100ths: initial}))

	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths)
	if !ok {
		t.Fatal("CurrentPositionLiftPercent100ths: ok = false")
	}

	if got, _ := v.(uint16); got != initial {
		t.Errorf("CurrentPositionLiftPercent100ths = %d, want %d", got, initial)
	}

	v2, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrTargetPositionLiftPercent100ths)
	if !ok {
		t.Fatal("TargetPositionLiftPercent100ths: ok = false")
	}

	if got, _ := v2.(uint16); got != initial {
		t.Errorf("TargetPositionLiftPercent100ths = %d, want %d", got, initial)
	}
}

// TestWindowCoveringServer_UpOrOpen drives the cover to fully open.
func TestWindowCoveringServer_UpOrOpen(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), InitialPositionPercent100ths: 10000}))
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdUpOrOpen, nil)
	if err != nil {
		t.Fatalf("UpOrOpen: %v", err)
	}

	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths)
	if got, _ := v.(uint16); got != 0 {
		t.Errorf("after UpOrOpen: CurrentPosition = %d, want 0", got)
	}
}

// TestWindowCoveringServer_DownOrClose drives the cover to fully closed.
func TestWindowCoveringServer_DownOrClose(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), InitialPositionPercent100ths: 0}))
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdDownOrClose, nil)
	if err != nil {
		t.Fatalf("DownOrClose: %v", err)
	}

	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths)
	if got, _ := v.(uint16); got != 10000 {
		t.Errorf("after DownOrClose: CurrentPosition = %d, want 10000", got)
	}
}

// TestWindowCoveringServer_StopMotion verifies that StopMotion on a
// travelling cover brings OperationalStatus back to 0.
func TestWindowCoveringServer_StopMotion(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), MoveStep: time.Hour}))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	status := func() uint8 {
		v, _ := srv.MatterRead(ctx, wcdef.AttrOperationalStatus)
		got, _ := v.(uint8)
		return got
	}
	if _, err := srv.MatterInvoke(ctx, wcdef.CmdDownOrClose, nil); err != nil {
		t.Fatalf("DownOrClose: %v", err)
	}
	if status() == 0 {
		t.Fatal("OperationalStatus = 0 while the cover closes")
	}
	if _, err := srv.MatterInvoke(ctx, wcdef.CmdStopMotion, nil); err != nil {
		t.Fatalf("StopMotion: %v", err)
	}
	if got := status(); got != 0 {
		t.Errorf("after StopMotion: OperationalStatus = %d, want 0", got)
	}
}

// TestWindowCoveringServer_GoToLiftPercentage moves the cover to a
// specific position through its generated request.
func TestWindowCoveringServer_GoToLiftPercentage(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	const target uint16 = 3500
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: target})
	if err != nil {
		t.Fatalf("GoToLiftPercentage: %v", err)
	}

	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths)
	if got, _ := v.(uint16); got != target {
		t.Errorf("after GoToLiftPercentage(%d): CurrentPosition = %d, want %d", target, got, target)
	}

	v2, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrTargetPositionLiftPercent100ths)
	if got, _ := v2.(uint16); got != target {
		t.Errorf("after GoToLiftPercentage(%d): TargetPosition = %d, want %d", target, got, target)
	}
}

// TestWindowCoveringServer_UnknownCommandReturnsError verifies that an
// unrecognised command ID returns a non-nil error.
func TestWindowCoveringServer_UnknownCommandReturnsError(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFF, nil)
	if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("unknown command: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
	}
}

// TestWindowCoveringServer_WriteReturnsError verifies that MatterWrite
// returns an error for read-only attributes (e.g. Type 0x0000).
func TestWindowCoveringServer_WriteReturnsError(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	// Type (0x0000) is read-only; writes must be rejected.
	_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrType, uint8(0))
	if specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Errorf("MatterWrite on read-only attribute Type: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
}

// TestWindowCoveringServer_WriteModeAccepted verifies that Mode (0x0017)
// writes are accepted and the new value is reflected by MatterRead.
// Mode is RW VM with constraint max 15 per matter.js
// window-covering-cluster.element.ts:79.
func TestWindowCoveringServer_WriteModeAccepted(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrMode, uint8(9)); err != nil {
		t.Fatalf("MatterWrite(Mode, 9): unexpected error: %v", err)
	}
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrMode)
	if !ok {
		t.Fatal("MatterRead(Mode): ok=false after write")
	}
	if got, _ := v.(uint8); got != 9 {
		t.Errorf("Mode after write = %d, want 9", got)
	}
}

// TestWindowCoveringServer_WriteModeConstraint verifies that Mode > 15
// returns ConstraintError per matter.js window-covering-cluster.element.ts:79 —
// the reserved-bit case of matter.js's BitmapWriteValidationTest.ts
// ("rejects a reserved bit with ConstraintError": 0x10, bit 4, is
// reserved).
func TestWindowCoveringServer_WriteModeConstraint(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrMode, uint8(16))
	if err == nil {
		t.Fatal("MatterWrite(Mode, 16) expected ConstraintError, got nil")
	}
	type statusCoder interface{ MatterStatusCode() contract.Status }
	sc, ok := err.(statusCoder)
	if !ok {
		t.Fatalf("error %v does not implement MatterStatusCode()", err)
	}
	if sc.MatterStatusCode() != contract.StatusConstraintError {
		t.Errorf("MatterStatusCode()=0x%02X, want StatusConstraintError (0x87)", sc.MatterStatusCode())
	}
}

// TestWindowCoveringServer_GoToLiftPercent_ConstraintMax10000 verifies that
// GoToLiftPercentage with pct > 10000 returns ConstraintError: matter.js's
// field is a percent100ths (window-covering-cluster.element.ts:95), a type
// whose constraint is "max 10000" (percent100ths.element.ts:12), at 2fc8945be.
func TestWindowCoveringServer_GoToLiftPercent_ConstraintMax10000(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 10001})
	if err == nil {
		t.Fatal("GoToLiftPercentage(10001) expected ConstraintError, got nil")
	}
	type statusCoder interface{ MatterStatusCode() contract.Status }
	sc, ok := err.(statusCoder)
	if !ok {
		t.Fatalf("error %v does not implement MatterStatusCode()", err)
	}
	if sc.MatterStatusCode() != contract.StatusConstraintError {
		t.Errorf("MatterStatusCode()=0x%02X, want StatusConstraintError (0x87)", sc.MatterStatusCode())
	}
}

// TestWindowCoveringServer_MatterAttributes lists all attribute IDs and
// verifies no duplicates are present.
func TestWindowCoveringServer_MatterAttributes(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	attrs := srv.MatterDescribe().Attributes
	if len(attrs) == 0 {
		t.Fatal("description Attributes returned empty slice")
	}

	seen := make(map[uint32]int, len(attrs))
	for _, id := range attrs {
		seen[uint32(id)]++
	}

	for id, count := range seen {
		if count > 1 {
			t.Errorf("attribute 0x%04X appears %d times in description Attributes", id, count)
		}
	}
}

// TestWindowCoveringServer_MatterReportable verifies the reportable list
// contains at least CurrentPositionLiftPercent100ths and OperationalStatus.
func TestWindowCoveringServer_MatterReportable(t *testing.T) {
	t.Parallel()

	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	reportable := srv.MatterDescribe().Reportable

	has := func(id uint32) bool {
		return slices.Contains(reportable, datatype.AttributeID(id))
	}

	if !has(uint32(wcdef.AttrCurrentPositionLiftPercent100ths)) {
		t.Error("description Reportable missing CurrentPositionLiftPercent100ths (0x000E)")
	}

	if !has(uint32(wcdef.AttrOperationalStatus)) {
		t.Error("description Reportable missing OperationalStatus (0x000A)")
	}
}

// TestParityMatterJS_WindowCoveringServesGlobalAttributes pins that the
// server answers FeatureMap (0xFFFC) and ClusterRevision (0xFFFD) itself.
// The dispatcher synthesises only the list-valued globals
// (endpoint/dispatcher.go synthesizeGlobalRead), so a server that leaves
// these two to it answers UNSUPPORTED_ATTRIBUTE on a concrete read and
// leaves them out of a wildcard read — the sibling reference servers
// (cluster/valve, cluster/modeselect) serve both. The revision is the one
// pinned against matter.js HEAD by
// TestParityMatterJS_WindowCoveringClusterRevision.
func TestParityMatterJS_WindowCoveringServesGlobalAttributes(t *testing.T) {
	t.Parallel()

	schema := loadSchema(t)
	js, ok := clusterEntry(schema, uint32(wcdef.ClusterID))
	if !ok {
		t.Fatalf("matter.js schema has no cluster 0x%04X (WindowCovering)", wcdef.ClusterID)
	}

	const featureMap = wcdef.FeatureLift | wcdef.FeaturePositionAwareLift // LF (bit 0) + PA_LF (bit 2), window-covering-cluster.element.ts:24,26
	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), Features: featureMap}))

	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		t.Fatal("FeatureMap (0xFFFC): ok=false — the dispatcher does not synthesise it, so the read answers UnsupportedAttribute")
	}
	if got, isU32 := v.(uint32); !isU32 || got != uint32(featureMap) {
		t.Errorf("FeatureMap = %v (%T), want uint32 0x%02X", v, v, featureMap)
	}

	v, ok = srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision (0xFFFD): ok=false — the dispatcher does not synthesise it, so the read answers UnsupportedAttribute")
	}
	if got, isU16 := v.(uint16); !isU16 || got != js.Revision {
		t.Errorf("ClusterRevision = %v (%T), want uint16 %d (matter.js HEAD)", v, v, js.Revision)
	}
}

// TestParityMatterJS_WindowCoveringGoToLiftPercentageAcceptsTheBridgeTagMap
// pins the payload a real controller's GoToLiftPercentage arrives in: the
// bridge decodes it through the generated definition (field 0,
// LiftPercent100thsValue, window-covering-cluster.element.ts:95) and hands
// over the generated request, which the server takes. The definition
// refuses a value above 10000 with CONSTRAINT_ERROR, and so does the
// server for an in-process caller.
func TestParityMatterJS_WindowCoveringGoToLiftPercentageAcceptsTheBridgeTagMap(t *testing.T) {
	t.Parallel()

	decode := func(pct uint64) (any, error) {
		e := tlv.NewEncoder()
		e.StartStruct(tlv.AnonymousTag())
		e.PutUint(tlv.ContextTag(0), pct)
		if err := e.EndContainer(); err != nil {
			t.Fatal(err)
		}
		payload, err := e.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		dec := tlv.NewDecoder(payload)
		el, err := dec.Next()
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadContainer(dec, el)
		if err != nil {
			t.Fatal(err)
		}
		return wcdef.Definition(versiontest.Profile()).Command(wcdef.CmdGoToLiftPercentage, spec.Request).DecodeRequest(n)
	}
	fields, err := decode(2500)
	if err != nil {
		t.Fatal(err)
	}
	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), Features: 0x05}))
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdGoToLiftPercentage, fields); err != nil {
		t.Fatalf("GoToLiftPercentage(%T): %v", fields, err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrTargetPositionLiftPercent100ths); v != uint16(2500) {
		t.Errorf("TargetPositionLiftPercent100ths = %v, want 2500", v)
	}

	var sc im.StatusCodeError
	if _, err := decode(10001); !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusConstraintError {
		t.Fatalf("definition decode of 10001: %v, want ConstraintError", err)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 10001})
	if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusConstraintError {
		t.Fatalf("GoToLiftPercentage(10001) error = %v, want ConstraintError", err)
	}
}

// TestParityMatterJS_WindowCoveringAcceptedCommands pins AcceptedCommandList
// to the commands the server handles and matter.js mandates
// for its features (window-covering-cluster.element.ts): UpOrOpen,
// DownOrClose, StopMotion always, GoToLiftPercentage with LF & PA_LF, and
// the optional GoToLiftPercentage with LF alone ("LF & PA_LF, [LF]").
func TestParityMatterJS_WindowCoveringAcceptedCommands(t *testing.T) {
	t.Parallel()
	lift := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), Features: 1 | 1<<2}))
	if got, want := lift.MatterDescribe().AcceptedCommands, []datatype.CommandID{0x00, 0x01, 0x02, 0x05}; !slices.Equal(got, want) {
		t.Errorf("LF|PA_LF AcceptedCommandList = %v, want %v", got, want)
	}
	// Lift without position awareness accepts GoToLiftPercentage too: it is
	// "LF & PA_LF, [LF]", optional there, and matter.js's server implements
	// it for every axis (goToLiftPercentage, WindowCoveringServer.ts:576-592
	// at 2fc8945be).
	plain := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), Features: 1}))
	if got, want := plain.MatterDescribe().AcceptedCommands, []datatype.CommandID{0x00, 0x01, 0x02, 0x05}; !slices.Equal(got, want) {
		t.Errorf("LF AcceptedCommandList = %v, want %v", got, want)
	}
	if got := lift.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Errorf("GeneratedCommandList = %v, want empty (every command answers with a status)", got)
	}
	// Every listed command is one MatterInvoke handles.
	for _, cmd := range lift.MatterDescribe().AcceptedCommands {
		var fields any
		if cmd == 0x05 {
			fields = wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 5000}
		}
		if _, err := lift.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, fields); err != nil {
			t.Errorf("listed command 0x%02X: %v", cmd, err)
		}
	}
}

// TestWindowCoveringMaintenanceMode: MaintenanceMode clears ConfigStatus
// Operational and answers DownOrClose and StopMotion BUSY until it is cleared;
// MotorDirectionReversed on a lift sets LiftMovementReversed; each
// ConfigStatus move is reported. Mirrors matter.js
// packages/node/src/behaviors/window-covering/WindowCoveringServer.ts:162-200
// and :289-292 (2fc8945be), the behaviour connectedhomeip's TC-WNCV-2.3
// steps 1 and 3 check.
func TestWindowCoveringMaintenanceMode(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile(), Features: 0x05}))
	var notes [][]datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; notes = append(notes, ids) })
	status := func() uint8 {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrConfigStatus)
		return v.(uint8)
	}
	if got := status(); got != 0x09 {
		t.Fatalf("ConfigStatus = 0x%02X, want 0x09 (Operational, LiftPositionAware)", got)
	}
	write := func(mode uint8) {
		t.Helper()
		if _, err := srv.MatterWrite(ctx, wcdef.AttrMode, mode); err != nil {
			t.Fatalf("MatterWrite(Mode, %d): %v", mode, err)
		}
	}
	write(0x01)
	if got := status(); got != 0x0D {
		t.Errorf("reversed: ConfigStatus = 0x%02X, want 0x0D", got)
	}
	write(0x04)
	if got := status(); got != 0x08 {
		t.Errorf("maintenance: ConfigStatus = 0x%02X, want 0x08", got)
	}
	for _, cmd := range []datatype.CommandID{wcdef.CmdDownOrClose, wcdef.CmdStopMotion} {
		_, err := srv.MatterInvoke(ctx, cmd, nil)
		var sc im.StatusCodeError
		if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusBusy {
			t.Errorf("command 0x%02X in maintenance: %v, want BUSY", cmd, err)
		}
	}
	write(0x00)
	if got := status(); got != 0x09 {
		t.Errorf("cleared: ConfigStatus = 0x%02X, want 0x09", got)
	}
	if _, err := srv.MatterInvoke(ctx, wcdef.CmdDownOrClose, nil); err != nil {
		t.Errorf("DownOrClose after maintenance: %v", err)
	}
	configNotes := 0
	for _, ids := range notes {
		for _, id := range ids {
			if id == wcdef.AttrConfigStatus {
				configNotes++
			}
		}
	}
	if configNotes != 3 {
		t.Errorf("ConfigStatus reported %d times, want 3", configNotes)
	}
}
