// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/camera"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestKitSettingsBesideHostServerOrWithoutPortRefused (issue #600): a
// declaration's kit settings — the WebRtcTransportProvider session bounds
// — are the kit server's. Beside a HostServer they are ErrConfiguration,
// as a port is; without the ProviderPort a negative bound is refused as
// negative and a positive one as unserved, instead of both being accepted
// and ignored. A plain HostServer is still accepted.
func TestKitSettingsBesideHostServerOrWithoutPortRefused(t *testing.T) {
	t.Parallel()
	streams := csdef.Declare{
		VideoStreamPort: boundStreams{}, AudioStreamPort: boundStreams{},
		SnapshotStreamPort: boundStreams{}, SnapshotCapturePort: boundStreams{},
	}
	host := func(t *testing.T) *camera.Provider {
		t.Helper()
		srv, err := camera.NewProvider(camera.ProviderConfig{Version: versiontest.Profile(), Port: boundProvider{}})
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	if _, err := newWith(CameraType(versiontest.Profile()), testOptions("plain-host"), streams, wpdef.Declare{HostServer: host(t)}); err != nil {
		t.Fatalf("a plain HostServer: %v, want accepted", err)
	}
	for _, decl := range []wpdef.Declare{
		{HostServer: host(t), MaxSessions: 1},
		{HostServer: host(t), MaxSessionsPerFabric: 1},
		{HostServer: host(t), EvictIdle: time.Minute},
		{HostServer: host(t), EvictAcrossFabrics: true},
	} {
		if _, err := newWith(CameraType(versiontest.Profile()), testOptions("host-settings"), streams, decl); !errors.Is(err, ErrConfiguration) {
			t.Errorf("%+v: %v, want ErrConfiguration", decl, err)
		}
	}
	for _, decl := range []wpdef.Declare{{MaxSessions: -1}, {MaxSessionsPerFabric: -1}} {
		if _, err := newWith(CameraType(versiontest.Profile()), testOptions("negative-no-port"), streams, decl); !errors.Is(err, camera.ErrNegativeMaxSessions) {
			t.Errorf("%+v: %v, want ErrNegativeMaxSessions", decl, err)
		}
	}
	if _, err := newWith(CameraType(versiontest.Profile()), testOptions("negative-evict-no-port"), streams, wpdef.Declare{EvictIdle: -time.Second}); !errors.Is(err, camera.ErrNegativeEvictIdle) {
		t.Errorf("negative EvictIdle without a port: %v, want ErrNegativeEvictIdle", err)
	}
	for _, decl := range []wpdef.Declare{{MaxSessions: 1}, {MaxSessionsPerFabric: 1}, {EvictIdle: time.Minute}, {EvictAcrossFabrics: true}} {
		if _, err := newWith(CameraType(versiontest.Profile()), testOptions("bound-no-port"), streams, decl); err == nil {
			t.Errorf("%+v without a ProviderPort: accepted, want refused", decl)
		}
	}
}
