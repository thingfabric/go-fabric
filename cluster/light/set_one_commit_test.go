// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light_test

import (
	"testing"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestSetIsOneCommit: one host SetAttributes that changes the colour and
// a plain attribute of ColorControl is one commit — the change listeners
// hear one Change (F-db91886c-10).
func TestSetIsOneCommit(t *testing.T) {
	t.Parallel()
	_, srv := fullColorControl(t)
	paritytest.SetIsOneCommit(t, "*light.ColorControlServer", srv, map[datatype.AttributeID]any{
		ccdef.AttrCurrentX: uint16(20000),
		ccdef.AttrOptions:  uint8(1),
	})
}
