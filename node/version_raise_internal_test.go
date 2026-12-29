// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// TestVersionIsRecordedWithItsRaise: an announcement whose raise failed (no
// ConfigurationVersion) leaves the stored Matter version, so the next one
// raises again; from the raise on, the version is among the values.
func TestVersionIsRecordedWithItsRaise(t *testing.T) {
	t.Parallel()
	n := &Node{version: versiontest.Preview(), logger: slog.New(slog.DiscardHandler)}
	topo := &endpoint.Topology{Version: versiontest.Profile()}
	values := map[store.SettingKey]string{}
	n.announceVersion(t.Context(), topo, "1.6.1", 0, values)
	if len(values) != 0 || n.versionRaised {
		t.Fatalf("a failed raise: values %v, raised %t; want none", values, n.versionRaised)
	}
	for _, root := range []uint32{7, 0} {
		values = map[store.SettingKey]string{}
		n.announceVersion(t.Context(), topo, "1.6.1", root, values)
		if got := values[store.Setting(matterVersionKey)]; got != versiontest.PreviewLevel || !n.versionRaised {
			t.Errorf("root %d: the version recorded is %q, raised %t; want %q", root, got, n.versionRaised, versiontest.PreviewLevel)
		}
	}
}
