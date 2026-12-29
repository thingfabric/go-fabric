// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestParityMatterJS_IdentifyTimeBounds: an IdentifyTime write above
// 65535 or below 0 is refused with CONSTRAINT_ERROR and leaves the
// attribute as it was — matter.js validateBoundaries
// (packages/types/src/tlv/TlvNumber.ts:145-156) with the status of
// ValidationError (packages/types/src/common/ValidationError.ts:16-27,
// Status.ConstraintError); a value of another type, which only a host can
// write, is INVALID_DATA_TYPE, the status of the DatatypeError of its state
// validation (packages/protocol/src/action/errors.ts:55-72), all at 2fc8945be.
func TestParityMatterJS_IdentifyTimeBounds(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	t.Cleanup(id.Close)
	for _, c := range []struct {
		value any
		want  contract.Status
	}{
		{uint64(70000), contract.StatusConstraintError},
		{uint32(65536), contract.StatusConstraintError},
		{int64(-1), contract.StatusConstraintError},
		{int(1 << 20), contract.StatusConstraintError},
		{"bad", contract.StatusInvalidDataType},
	} {
		_, err := id.MatterWrite(ctx, 0x0000, c.value)
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != c.want {
			t.Errorf("IdentifyTime %T(%v): %v, want status 0x%02X", c.value, c.value, err, c.want)
		}
		if v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != uint16(0) {
			t.Fatalf("IdentifyTime %v after the refused %v, want 0", v, c.value)
		}
	}
	if _, err := id.MatterWrite(ctx, 0x0000, uint64(65535)); err != nil {
		t.Fatalf("IdentifyTime 65535: %v", err)
	}
}

// TestParityMatterJS_IdentifyCommandTimeBounds: the Identify command
// refuses the IdentifyTime values the attribute write refuses, one out of range
// with the same status and one of another type with INVALID_ACTION, and leaves a running identify alone; coercing them to 0
// would stop it and answer success.
func TestParityMatterJS_IdentifyCommandTimeBounds(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile()}))
	t.Cleanup(id.Close)
	if _, err := id.MatterInvoke(ctx, 0x00, map[uint8]any{0: uint64(30)}); err != nil {
		t.Fatalf("Identify(30): %v", err)
	}
	for _, c := range []struct {
		fields any
		want   contract.Status
	}{
		{map[uint8]any{0: uint64(70000)}, contract.StatusConstraintError},
		{uint32(65536), contract.StatusConstraintError},
		{int64(-1), contract.StatusConstraintError},
		{"bad", contract.StatusInvalidAction},
	} {
		_, err := id.MatterInvoke(ctx, 0x00, c.fields)
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != c.want {
			t.Errorf("Identify(%T %v): %v, want status %v", c.fields, c.fields, err, c.want)
		}
		if v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v == uint16(0) {
			t.Fatalf("the refused Identify(%v) stopped the running identify", c.fields)
		}
	}
}

// TestParityMatterJS_IdentifyCountdownZeroReported: the countdown reaching
// zero is reported once and advances the DataVersion, the per-second ticks
// are not — matter.js IdentifyServer.ts:46-57 at 2fc8945be (a countdown
// step is quiet unless it reaches 0).
func TestParityMatterJS_IdentifyCountdownZeroReported(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	id := mustNew(core.NewIdentify(core.IdentifyConfig{Version: versiontest.Profile(), Clock: clk}))
	t.Cleanup(id.Close)
	var (
		mu      sync.Mutex
		changes [][]datatype.AttributeID
	)
	id.OnAttributeChange(func(_ context.Context, c contract.Change) {
		mu.Lock()
		changes = append(changes, c.Attributes)
		mu.Unlock()
	})
	if _, err := id.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, uint16(3)); err != nil {
		t.Fatal(err)
	}
	version := id.MatterDataVersion()
	for want := uint16(2); ; want-- {
		for range 10_000 {
			if clk.Pending() > 0 {
				break
			}
			clk.Yield()
		}
		clk.Advance(time.Second)
		for range 10_000 {
			if v, _ := id.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v == want {
				break
			}
			clk.Yield()
		}
		if want == 0 {
			break
		}
	}
	for range 10_000 {
		mu.Lock()
		n := len(changes)
		mu.Unlock()
		if n > 0 {
			break
		}
		clk.Yield()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(changes) != 1 || len(changes[0]) != 1 || changes[0][0] != 0x0000 {
		t.Fatalf("changes %v, want IdentifyTime once, at zero", changes)
	}
	if id.MatterDataVersion() == version {
		t.Error("the DataVersion did not advance when the countdown reached zero")
	}
}
