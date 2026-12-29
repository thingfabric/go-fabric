// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"testing"
	"time"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetAttributesIsOneCommit: one host set of OnOff and OnTime is one
// commit.
func TestSetAttributesIsOneCommit(t *testing.T) {
	t.Parallel()
	srv, err := onoff.New(onoff.Config{
		Version:  versiontest.Profile(),
		Features: onoffdef.FeatureLighting, TimeSource: clocktest.New(time.Unix(0, 0)),
		Sink: funcSink(func(context.Context, bool) error { return nil }),
	})
	if err != nil {
		t.Fatal(err)
	}
	paritytest.SetIsOneCommit(t, "*onoff.Server", srv, map[datatype.AttributeID]any{
		onoffdef.AttrOnOff: true, onoffdef.AttrOnTime: uint16(30),
	})
}
