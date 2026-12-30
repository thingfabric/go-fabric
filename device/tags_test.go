// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
)

// TestNewRefusesAManufacturerTagWithoutLabel: Options.Tags the Descriptor
// refuses fail New; the zero value of MfgCode is a manufacturer code too.
func TestNewRefusesAManufacturerTagWithoutLabel(t *testing.T) {
	t.Parallel()
	_, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("lamp"), Tags: []device.SemanticTag{{NamespaceId: 7, Tag: 1}}})
	if !errors.Is(err, device.ErrConfiguration) || !errors.Is(err, core.ErrTagWithoutLabel) {
		t.Errorf("New = %v, want ErrConfiguration and ErrTagWithoutLabel", err)
	}
}
