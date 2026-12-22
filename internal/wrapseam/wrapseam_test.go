// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package wrapseam_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// serverOf is a generated server of an empty definition with the id.
func serverOf(t *testing.T, id uint32) *specserver.Server {
	t.Helper()
	srv, err := specserver.New(&spec.Cluster{ID: datatype.ClusterID(id), Name: "X", Revision: 1}, specserver.Selection{}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// TestOfBindsAServerOfItsClusterOnly (review finding #102): a server of
// the typed server's cluster is bound, nil stays nil, and a server of
// another cluster is refused — by Of with specserver.ErrWrongCluster, by
// Wrap with a panic.
func TestOfBindsAServerOfItsClusterOnly(t *testing.T) {
	t.Parallel()
	if s, err := wrapseam.Of[onoffdef.Server](nil, nil); s != nil || err != nil {
		t.Errorf("no server: %v, %v", s, err)
	}
	own := serverOf(t, uint32(onoffdef.ClusterID))
	if s := wrapseam.Wrap[onoffdef.Server](own); s.Underlying() != own {
		t.Error("the typed server does not hold its server")
	}
	other := serverOf(t, uint32(onoffdef.ClusterID)+1)
	if s, err := wrapseam.Of[onoffdef.Server](other, nil); s != nil || !errors.Is(err, specserver.ErrWrongCluster) {
		t.Errorf("another cluster: %v, %v; want ErrWrongCluster", s, err)
	}
	defer func() {
		if recover() == nil {
			t.Error("Wrap of a server of another cluster did not panic")
		}
	}()
	wrapseam.Wrap[onoffdef.Server](other)
}
