// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// laterHost is a host that applies an Options or OnLevel write later: its
// state does not show the write when the setter returns. calls counts the
// setter calls.
type laterHost struct {
	*fakeHost
	calls int
}

func (l *laterHost) SetOptions(context.Context, lvldef.OptionsBitmap) error {
	l.calls++
	return nil
}

func (l *laterHost) SetOnLevel(context.Context, *uint8) error {
	l.calls++
	return nil
}

// TestLevelWriteVerdictIsTheWrittenValueAgainstTheHeldOne pins that an
// Options or OnLevel write's verdict compares the written value with the
// one the host holds, before the host is called: the held value reaches
// no setter and answers unchanged, another reaches the setter and answers
// changed — whatever the host's state reads when the setter returns.
// matter.js notes a change, and runs a reactor, only for a value that
// differs from the held one (#noteIfChanged, Datasource.ts:1692-1711 at
// 2fc8945be); its
// LevelControlServer reacts to OnOff's onOff$Changed alone
// (packages/node/src/behaviors/level-control/LevelControlServer.ts:275-277),
// not to a write of Options or OnLevel.
func TestLevelWriteVerdictIsTheWrittenValueAgainstTheHeldOne(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, tc := range []struct {
		name          string
		attr          datatype.AttributeID
		held, written any
	}{
		{"Options", lvldef.AttrOptions, uint64(0), uint64(1)},
		{"OnLevel", lvldef.AttrOnLevel, uint64(100), uint64(120)},
		{"OnLevel null", lvldef.AttrOnLevel, uint64(100), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := &laterHost{fakeHost: &fakeHost{level: 50, levelKnown: true, onLevel: 100, onKnown: true}}
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host, Features: lvldef.FeatureOnOff}))
			e := serve(t, srv)
			v0 := e.version()
			if changed, err := e.write(ctx, tc.attr, tc.held); err != nil || changed || host.calls != 0 || e.version() != v0 {
				t.Errorf("the held %v: changed %v, %v, setter calls %d, DataVersion %d → %d; want unchanged, no call, no advance",
					tc.held, changed, err, host.calls, v0, e.version())
			}
			if changed, err := e.write(ctx, tc.attr, tc.written); err != nil || !changed || host.calls != 1 || e.version() != v0+1 {
				t.Errorf("%v over the held %v: changed %v, %v, setter calls %d, DataVersion %d → %d; want changed, one call, one advance",
					tc.written, tc.held, changed, err, host.calls, v0, e.version())
			}
		})
	}
}
