// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestIdentify_MatterAcceptedCommands_IncludesTriggerEffect verifies that
// Identify.MatterDescribe().AcceptedCommands lists both the mandatory Identify command
// (0x00) and the optional TriggerEffect command (0x40), which the server
// accepts on every endpoint (by_design
// BD-Matter-Identify-TriggerEffectEverywhere).
func TestIdentify_MatterAcceptedCommands_IncludesTriggerEffect(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))

	cmds := id.MatterDescribe().AcceptedCommands
	if len(cmds) == 0 {
		t.Fatal("description AcceptedCommands returned empty slice")
	}

	const (
		cmdIdentify      uint32 = 0x00
		cmdTriggerEffect uint32 = 0x40
	)
	has := make(map[uint32]bool, len(cmds))
	for _, c := range cmds {
		has[uint32(c)] = true
	}
	if !has[cmdIdentify] {
		t.Errorf("description AcceptedCommands missing Identify (0x00)")
	}
	if !has[cmdTriggerEffect] {
		t.Errorf("description AcceptedCommands missing TriggerEffect (0x40)")
	}
}

// TestIdentify_MatterGeneratedCommands_Nil verifies that
// The description's GeneratedCommands returns nil (Identify carries no response payload).
func TestIdentify_MatterGeneratedCommands_Nil(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	if got := id.MatterDescribe().GeneratedCommands; got != nil {
		t.Errorf("description GeneratedCommands = %v, want nil", got)
	}
}

func TestIdentify_ClusterID(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	if got := id.MatterDescribe().ID; got != 0x0003 {
		t.Fatalf("description ID = 0x%04X, want 0x0003", got)
	}
}

func TestIdentify_MatterDataVersionInitialZero(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	// The name is historical: the initial DataVersion is a random non-zero
	// uint32 (contract/dataversion.go), never 0, and a read does not bump
	// it.
	v := id.MatterDataVersion()
	if v == 0 {
		t.Fatal("initial DataVersion is 0, want a random non-zero value")
	}
	if again := id.MatterDataVersion(); again != v {
		t.Fatalf("DataVersion moved from %d to %d without a write", v, again)
	}
}

func TestIdentify_ReadAllAttributes(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	cases := []struct {
		attrID datatype.AttributeID
		name   string
	}{
		{0x0000, "IdentifyTime"},
		{0x0001, "IdentifyType"},
		{spec.AttrFeatureMap, "FeatureMap"},
		{spec.AttrClusterRevision, "ClusterRevision"},
	}
	for _, tc := range cases {
		v, ok := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attrID)
		if !ok {
			t.Errorf("MatterRead(0x%04X %s) = (_, false), want true", tc.attrID, tc.name)
		}
		_ = v
	}
}

func TestIdentify_ReadUnknownAttrReturnsFalse(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	if _, ok := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xBEEF); ok {
		t.Fatal("MatterRead(0xBEEF) = true, want false for unknown attr")
	}
}

func TestIdentify_ReadIdentifyTimeDefaultZero(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	v, ok := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("IdentifyTime: ok=false")
	}
	if v.(uint16) != 0 {
		t.Fatalf("IdentifyTime = %v, want 0", v)
	}
}

func TestIdentify_ReadIdentifyTypeIsNone(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	v, ok := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("IdentifyType: ok=false")
	}
	if v.(uint8) != 0 {
		t.Fatalf("IdentifyType = %v, want 0 (None)", v)
	}
}

func TestIdentify_WriteIdentifyTimeUint16(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	_, err := id.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, uint16(5))
	if err != nil {
		t.Fatalf("MatterWrite IdentifyTime uint16: %v", err)
	}
	v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if v.(uint16) != 5 {
		t.Fatalf("IdentifyTime = %v, want 5", v)
	}
}

func TestIdentify_WriteIdentifyTimeUint32(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	_, err := id.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, uint32(7))
	if err != nil {
		t.Fatalf("MatterWrite IdentifyTime uint32: %v", err)
	}
	v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if v.(uint16) != 7 {
		t.Fatalf("IdentifyTime = %v, want 7", v)
	}
}

func TestIdentify_WriteIdentifyTimeUint64(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	_, err := id.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, uint64(3))
	if err != nil {
		t.Fatalf("MatterWrite IdentifyTime uint64: %v", err)
	}
}

func TestIdentify_WriteIdentifyTimeInt(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	_, err := id.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, int(9))
	if err != nil {
		t.Fatalf("MatterWrite IdentifyTime int: %v", err)
	}
}

func TestIdentify_WriteIdentifyTimeInt64(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	_, err := id.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, int64(2))
	if err != nil {
		t.Fatalf("MatterWrite IdentifyTime int64: %v", err)
	}
}

func TestIdentify_WriteIdentifyTimeNilCoercesToZero(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	_, err := id.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, nil)
	if err != nil {
		t.Fatalf("MatterWrite IdentifyTime nil: %v", err)
	}
	v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if v.(uint16) != 0 {
		t.Fatalf("IdentifyTime after nil write = %v, want 0", v)
	}
}

func TestIdentify_WriteIdentifyTimeUnsupportedTypeReturnsError(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	_, err := id.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, "bad")
	if specserver.StatusOf(err) != contract.StatusInvalidDataType {
		t.Fatalf("IdentifyTime of an unsupported type: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusInvalidDataType)
	}
}

func TestIdentify_WriteReadOnlyAttrReturnsError(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	_, err := id.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001 /* IdentifyType, read-only */, uint8(0))
	if specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Fatalf("read-only IdentifyType write: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
}

func TestIdentify_DataVersionBumpsAfterWrite(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	v0 := id.MatterDataVersion()
	if _, err := id.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, uint16(5)); err != nil {
		t.Fatalf("MatterWrite: %v", err)
	}
	v1 := id.MatterDataVersion()
	if v1 <= v0 {
		t.Fatalf("DataVersion did not increase after write: %d → %d", v0, v1)
	}
}

func TestIdentify_InvokeIdentifyCommand(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	resp, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, uint16(3))
	if err != nil {
		t.Fatalf("MatterInvoke Identify: %v", err)
	}
	if resp != nil {
		t.Fatalf("Identify response = %v, want nil (status-only)", resp)
	}
}

func TestIdentify_InvokeIdentifyCommandWithNilFields(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	_, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, nil)
	if err != nil {
		t.Fatalf("MatterInvoke Identify(nil): %v", err)
	}
}

func TestIdentify_DataVersionBumpsAfterInvoke(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	v0 := id.MatterDataVersion()
	if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, uint16(2)); err != nil {
		t.Fatalf("MatterInvoke: %v", err)
	}
	v1 := id.MatterDataVersion()
	if v1 <= v0 {
		t.Fatalf("DataVersion did not increase after invoke: %d → %d", v0, v1)
	}
}

func TestIdentify_InvokeTriggerEffect(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	// TriggerEffect (0x40) without a host's handler does nothing and succeeds.
	resp, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x40, nil)
	if err != nil {
		t.Fatalf("MatterInvoke TriggerEffect: %v", err)
	}
	if resp != nil {
		t.Fatalf("TriggerEffect response = %v, want nil", resp)
	}
}

func TestIdentify_InvokeUnknownCmdReturnsError(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	for _, cmdID := range []uint32{0x01, 0x02, 0xFF} {
		_, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.CommandID(cmdID), nil)
		if err == nil {
			t.Errorf("MatterInvoke(0x%02X) expected error, got nil", cmdID)
		}
	}
}

func TestIdentify_MatterReportableContainsIdentifyTime(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	list := id.MatterDescribe().Reportable
	if slices.Contains(list, 0x0000) {
		return
	}
	t.Fatalf("description Reportable = %v — missing IdentifyTime (0x0000)", list)
}

func TestIdentify_MatterAttributesContainsBothAttrs(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	list := id.MatterDescribe().Attributes
	have := make(map[uint32]bool, len(list))
	for _, attrID := range list {
		have[uint32(attrID)] = true
	}
	for _, want := range []uint32{0x0000, 0x0001} {
		if !have[want] {
			t.Errorf("description Attributes missing attr 0x%04X", want)
		}
	}
}

// TestIdentify_CloseStopsTheCountdownAndIsIdempotent pins the disposal
// contract the endpoint layer relies on: once the endpoint hosting an
// Identify server disappears, Close() must terminate its countdown and no
// later write may resurrect it — otherwise a stray goroutine ticks for the
// remaining IdentifyTime (up to 65535 s ≈ 18 h). Close is also called from
// more than one teardown path, so it must tolerate repeats.
// Mirrors matter.js
// packages/node/src/behaviors/identify/IdentifyServer.ts [Symbol.asyncDispose].
func TestIdentify_CloseStopsTheCountdownAndIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))

	if _, err := id.MatterInvoke(ctx, 0x00, uint16(600)); err != nil {
		t.Fatalf("MatterInvoke(Identify): %v", err)
	}
	id.Close()
	id.Close() // idempotent — a second teardown must not panic.

	// The attribute stays writable (the cluster is not an error surface
	// after disposal) but the countdown must not restart.
	if _, err := id.MatterWrite(ctx, 0x0000, uint16(5)); err != nil {
		t.Fatalf("MatterWrite(IdentifyTime) after Close: %v", err)
	}
	got, ok := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("MatterRead(IdentifyTime) reported the attribute as absent after Close")
	}
	if got != uint16(5) {
		t.Fatalf("IdentifyTime = %v, want uint16(5)", got)
	}
}

// TestCoreClustersRejectUnknownCommandsWithTypedStatus pins that the
// default branch of MatterInvoke carries the typed
// [im.ErrUnsupportedCommand] rather than a plain error whose wording the
// dispatcher has to guess at. Matter §8.10.1 wants UnsupportedCommand
// (0x81) for a command a cluster does not implement; FAILURE (0x01) —
// what an unrecognised error string maps to — reads as a device fault.
func TestCoreClustersRejectUnknownCommandsWithTypedStatus(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	ac := newAccessControl(t)
	descriptor := defaultDescriptor(t)

	for name, invoke := range map[string]func() error{
		"Identify": func() error {
			_, err := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()})).MatterInvoke(ctx, 0x7F, nil)
			return err
		},
		"AccessControl": func() error {
			_, err := ac.MatterInvoke(ctx, 0x00, nil)
			return err
		},
		"Descriptor": func() error {
			_, err := descriptor.MatterInvoke(ctx, 0x00, nil)
			return err
		},
	} {
		err := invoke()
		if !errors.Is(err, im.ErrUnsupportedCommand) {
			t.Errorf("%s: err = %v, want an error matching im.ErrUnsupportedCommand", name, err)
		}
		var sce im.StatusCodeError
		errors.As(err, &sce)
		if sce == nil || sce.MatterStatusCode() != contract.StatusUnsupportedCommand {
			t.Errorf("%s: status = %v, want StatusUnsupportedCommand", name, err)
		}
	}
}

// TestIdentify_InvokeIdentifyCommandWithBridgeTagMap pins the map by
// context tag, map[uint8]any{0: uint64(IdentifyTime)} (cluster/wire
// DecodeGenericTagMap), as a form of the Identify command's fields: a host
// that decoded the payload itself hands it over, while the bridge decodes
// into identifydef.IdentifyRequest. A server that cannot read that shape
// never starts the countdown.
func TestIdentify_InvokeIdentifyCommandWithBridgeTagMap(t *testing.T) {
	t.Parallel()
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	t.Cleanup(id.Close)
	if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, map[uint8]any{0: uint64(30)}); err != nil {
		t.Fatalf("MatterInvoke Identify(map[uint8]any): %v", err)
	}
	v, ok := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("IdentifyTime: ok=false")
	}
	if got := v.(uint16); got != 30 {
		t.Fatalf("IdentifyTime after Identify(30) = %d, want 30", got)
	}
}

// effectRecorder is a host IdentifyHandler that records the effects
// TriggerEffect hands it.
type effectRecorder struct{ effects [][2]uint8 }

func (*effectRecorder) MatterIdentify(context.Context, uint16) error { return nil }

func (r *effectRecorder) MatterTriggerEffect(_ context.Context, effect, variant uint8) error {
	r.effects = append(r.effects, [2]uint8{effect, variant})
	return nil
}

// TestIdentifyTriggerEffectUndefinedValuesParityMatterJS ports
// ProtocolServiceTest.ts:505-514 and :516-538 at 2fc8945be
// ("with cluster-specific handling of invalid requests"): TriggerEffect's
// fields are not validated (IdentifyServer.ts:212-216, validate = false),
// so an EffectIdentifier the enum does not define is answered SUCCESS and
// handed over as received, and an EffectVariant it does not define runs
// as Default (:157-160).
func TestIdentifyTriggerEffectUndefinedValuesParityMatterJS(t *testing.T) {
	t.Parallel()
	invoke := func(t *testing.T, req identifydef.TriggerEffectRequest) [][2]uint8 {
		t.Helper()
		id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
		rec := &effectRecorder{}
		id.SetHandler(rec)
		if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), identifydef.CmdTriggerEffect, req); err != nil {
			t.Fatalf("TriggerEffect %+v: %v, want SUCCESS", req, err)
		}
		return rec.effects
	}
	t.Run("accepts an identify effect the enum does not define", func(t *testing.T) {
		t.Parallel()
		got := invoke(t, identifydef.TriggerEffectRequest{EffectIdentifier: 3, EffectVariant: identifydef.EffectVariantDefault})
		if !slices.Equal(got, [][2]uint8{{3, 0}}) {
			t.Errorf("effects %v, want [[3 0]]", got)
		}
	})
	t.Run("runs the default identify effect variant for a variant the enum does not define", func(t *testing.T) {
		t.Parallel()
		got := invoke(t, identifydef.TriggerEffectRequest{EffectIdentifier: identifydef.EffectIdentifierBlink, EffectVariant: 0x42})
		if !slices.Equal(got, [][2]uint8{{uint8(identifydef.EffectIdentifierBlink), uint8(identifydef.EffectVariantDefault)}}) {
			t.Errorf("effects %v, want Blink with Default", got)
		}
	})
}
