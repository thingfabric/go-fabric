// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/internal/versiondef"
)

// TestConfigWithoutAVersionIsRefused: a constructor whose configuration names
// no Matter version says so, by the configuration's name, before anything else.
func TestConfigWithoutAVersionIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config string
		build  func() error
	}{
		"NewOperationalState":           {"opstate.Config", func() error { _, err := opstate.NewOperationalState(opstate.Config{}); return err }},
		"NewRvcOperationalState":        {"opstate.Config", func() error { _, err := opstate.NewRvcOperationalState(opstate.Config{}); return err }},
		"NewOvenCavityOperationalState": {"opstate.Config", func() error { _, err := opstate.NewOvenCavityOperationalState(opstate.Config{}); return err }},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
