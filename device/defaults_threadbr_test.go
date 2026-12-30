// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	tbrmdef "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	"thingfabric.dev/go-fabric/cluster/threadbr"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/thread/otbr"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

// threadbrCases are TestSelfHeldDefaults' cases of the Thread Border
// Router servers: a ThreadBorderRouter on a fake OTBR.
func threadbrCases() (cases []struct {
	cluster datatype.ClusterID
	build   func() (*Device, error)
	want    any
},
) {
	build := func() (*Device, error) {
		srv := otbrtest.New(otbrtest.Options{})
		c, err := otbr.NewClient(otbr.Config{Host: srv.Host(), Port: srv.Port(), Clock: clocktest.New(time.Unix(0, 0))})
		if err != nil {
			return nil, err
		}
		br, err := otbr.NewBorderRouter(c, otbr.BorderRouterConfig{Name: "kit OTBR", ThreadVersion: 5})
		if err != nil {
			return nil, err
		}
		return newWith(ThreadBorderRouterType(versiontest.Profile()), testOptions("tbr"), tbrmdef.Declare{BorderRouter: br})
	}
	return []struct {
		cluster datatype.ClusterID
		build   func() (*Device, error)
		want    any
	}{
		{tbrmdef.ClusterID, build, (*threadbr.ManagementServer)(nil)},
		{0x0035, build, (*threadbr.DiagnosticsServer)(nil)},
	}
}
