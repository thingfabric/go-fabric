// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spectest_test

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/custom/wago"
	"thingfabric.dev/go-fabric/cluster/custom/windowcoveringextension"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	windowdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
)

// TestCustomChecks: the checks of the clusters and extensions outside the
// Matter model accept what the snapshot gives and report a changed name, an
// element that is missing and one the standard cluster has.
func TestCustomChecks(t *testing.T) {
	t.Parallel()
	spectest.CheckCustomDefinition(t, wago.Definition)
	spectest.CheckCustomExtension(t, windowcoveringextension.Extension)

	def := *wago.Definition
	def.Attributes = slices.Clone(def.Attributes)
	def.Attributes[0].Name = "Changed"
	r := &recorder{TB: t}
	spectest.CheckCustomDefinition(r, &def)
	wantReport(t, "a changed name", r.errs, "directlyConnected missing")

	ext := *windowcoveringextension.Extension
	ext.Attributes = ext.Attributes[1:]
	missing := &recorder{TB: t}
	spectest.CheckCustomExtension(missing, &ext)
	ext.Attributes = append([]spec.Attribute{*windowdef.Definition.Attribute(windowdef.AttrType)}, ext.Attributes...)
	standard := &recorder{TB: t}
	spectest.CheckCustomExtension(standard, &ext)
	wantReport(t, "a missing element", missing.errs, "WagoTravelTimeUp missing")
	wantReport(t, "an element of the standard cluster", standard.errs, "the standard cluster has the attribute 0x0000")
}
