// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package alarm_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/alarm"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
)

// laterAlarm is a host that applies a write later: its state does not
// show the write when the setter returns. calls counts the setter calls.
type laterAlarm struct {
	mu    sync.Mutex
	st    smokedef.State
	calls int
}

func (l *laterAlarm) SmokeCOState(_ context.Context) smokedef.State {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.st
}

func (l *laterAlarm) SetSmokeSensitivityLevel(context.Context, smokedef.SensitivityEnum) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	return nil
}

// TestSmokeSensitivityWriteVerdictIsTheWrittenValueAgainstTheHeldOne
// pins that a SmokeSensitivityLevel write's verdict compares the written
// level with the one the host holds, before the host is called: the held
// level reaches no setter and answers unchanged, another reaches the
// setter and answers changed — whatever the host's state reads when the
// setter returns. matter.js notes a change, and runs a reactor, only for
// a value that differs from the held one (#noteIfChanged,
// Datasource.ts:1692-1711 at 2fc8945be), and its SmokeCoAlarmServer adds
// no behaviour to a write: the base class has initialize alone
// (SmokeCoAlarmBaseServer, SmokeCoAlarmServer.ts:18-42).
func TestSmokeSensitivityWriteVerdictIsTheWrittenValueAgainstTheHeldOne(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	host := &laterAlarm{st: smokedef.State{SmokeSensitivityLevel: smokedef.SensitivityStandard}}
	srv, err := alarm.New(alarm.Config{
		Version: versiontest.Profile(),
		Source:  host, Features: smokedef.FeatureSmokeAlarm, Attributes: []datatype.AttributeID{smokedef.AttrSmokeSensitivityLevel},
	})
	if err != nil {
		t.Fatal(err)
	}
	v0 := srv.MatterDataVersion()
	if changedIDs, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(smokedef.SensitivityStandard)); err != nil || (len(changedIDs) > 0) || host.calls != 0 || srv.MatterDataVersion() != v0 {
		t.Errorf("the held level: changed %v, %v, setter calls %d, DataVersion %d → %d; want unchanged, no call, no advance",
			(len(changedIDs) > 0), err, host.calls, v0, srv.MatterDataVersion())
	}
	if changedIDs, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(smokedef.SensitivityLow)); err != nil || len(changedIDs) == 0 || host.calls != 1 || srv.MatterDataVersion() != v0+1 {
		t.Errorf("Low over Standard: changed %v, %v, setter calls %d, DataVersion %d → %d; want changed, one call, one advance",
			(len(changedIDs) > 0), err, host.calls, v0, srv.MatterDataVersion())
	}
}
