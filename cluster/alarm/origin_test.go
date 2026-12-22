// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package alarm_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/im"
)

// TestSmokeCoAlarmOrigins is the origin audit of the pull SmokeCoAlarm
// server. The state lives in the host's StateSource, so the server holds
// nothing of its own and reports no attribute change itself (it is no
// contract.AttributeChangeNotifier, which spectest.CheckOrigins needs; the
// source's ChangeNotifier is the route a change takes): the host's Set is
// refused (ErrNotHeld), SelfTestRequest and a controller's write of the
// writable SmokeSensitivityLevel reach the source, and the read-only
// attributes refuse a write.
func TestSmokeCoAlarmOrigins(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	srv := newFull(t, d)

	muted := smokedef.MuteStateMuted
	if err := wrapseam.Wrap[smokedef.Server](srv).Set(context.Background(), smokedef.Patch{DeviceMuted: &muted}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("host set: %v, want ErrNotHeld", err)
	}
	if _, err := srv.MatterInvoke(ctx, smokedef.CmdSelfTestRequest, nil); err != nil || d.selfTests != 1 {
		t.Errorf("command: %v, the source saw %d self-tests, want one", err, d.selfTests)
	}
	// Low differs from the level the device holds (High, the zero value):
	// a level equal to the held one reaches no setter.
	if _, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(smokedef.SensitivityLow)); err != nil ||
		!slices.Equal(d.written, []smokedef.SensitivityEnum{smokedef.SensitivityLow}) {
		t.Errorf("controller write: %v, the source saw %v, want Low", err, d.written)
	}
	var sce im.StatusCodeError
	if _, err := srv.MatterWrite(ctx, smokedef.AttrExpressedState, uint64(0)); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedWrite {
		t.Errorf("a write of the read-only ExpressedState: %v, want UNSUPPORTED_WRITE", err)
	}
}
