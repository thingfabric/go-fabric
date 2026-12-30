// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"testing"

	launcherdef "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestBasicVideoPlayerLauncherByVersion: a BasicVideoPlayer may have an
// ApplicationLauncher at Matter 1.7, served by the declared port and read
// through the device's accessor. At 1.6 the type does not list the cluster.
func TestBasicVideoPlayerLauncherByVersion(t *testing.T) {
	t.Parallel()
	catalogs := []uint16{123}
	launcher := launcherdef.Declare{
		AppLauncher: mediaPort{}, Features: launcherdef.FeatureApplicationPlatform, Initial: launcherdef.Patch{CatalogList: &catalogs},
	}
	player := func(line string, more ...Declaration) *BasicVideoPlayer {
		t.Helper()
		d, err := NewBasicVideoPlayer(t.Context(), optionsAt("player-"+line, line), append(testWith(t, "BasicVideoPlayer"), more...)...)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if srv := player("1.7").ApplicationLauncher(); srv != nil {
		t.Errorf("the optional launcher is mounted undeclared: %v", srv)
	}
	d := player("1.7", launcher)
	srv := d.ApplicationLauncher()
	if srv == nil {
		t.Fatal("no ApplicationLauncher at 1.7")
	}
	if st := srv.Get(t.Context()); len(st.CatalogList) != 1 || st.CatalogList[0] != catalogs[0] {
		t.Errorf("CatalogList %v, want the declared %v", st.CatalogList, catalogs)
	}
	for _, c := range BasicVideoPlayerType(versiontest.Profile()).Servers {
		if c.ID == launcherdef.ClusterID {
			t.Errorf("Matter %s lists the launcher as %q", versiontest.Current, c.Conformance)
		}
	}
}
