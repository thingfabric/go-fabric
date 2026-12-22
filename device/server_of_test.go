// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	colorcontroldef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// TestServerOf (review finding #102): the typed server of a cluster on
// any device is the one the device mounts, the same the device type's
// accessor answers; a cluster the device does not serve, and a nil
// device, are ErrClusterNotServed — never a typed server over a server of
// another cluster.
func TestServerOf(t *testing.T) {
	t.Parallel()
	d, err := NewDimmableLight(context.Background(), testOptions("server-of"))
	if err != nil {
		t.Fatal(err)
	}
	lc, err := ServerOf[levelcontroldef.Server](d.Device)
	if err != nil {
		t.Fatal(err)
	}
	if lc.Underlying() != d.Server(levelcontroldef.ClusterID) || lc.Underlying() != d.LevelControl().Underlying() {
		t.Errorf("ServerOf over %T, the accessor over %T", lc.Underlying(), d.LevelControl().Underlying())
	}
	if err := lc.Set(context.Background(), levelcontroldef.Patch{CurrentLevel: new(spec.ValueOf(uint8(42)))}); err != nil {
		t.Fatal(err)
	}
	if got := d.LevelControl().Get(context.Background()).CurrentLevel; got == nil || *got != 42 {
		t.Errorf("CurrentLevel %v after a Set through ServerOf, want 42", got)
	}
	if _, err := ServerOf[onoffdef.Server](d.Device); err != nil {
		t.Errorf("OnOff: %v", err)
	}
	if s, err := ServerOf[colorcontroldef.Server](d.Device); s != nil || !errors.Is(err, ErrClusterNotServed) {
		t.Errorf("ColorControl on a dimmable light: %v, %v; want ErrClusterNotServed", s, err)
	}
	if s, err := ServerOf[onoffdef.Server](nil); s != nil || !errors.Is(err, ErrClusterNotServed) {
		t.Errorf("a nil device: %v, %v; want ErrClusterNotServed", s, err)
	}
	// A declaration's hooks never go on a server of another cluster.
	decl := onoffdef.Declare{OnWrite: func(context.Context, onoffdef.State, datatype.AttributeID) error { return nil }}.ClusterDeclaration()
	if err := decl.Attach(d.Server(levelcontroldef.ClusterID)); !errors.Is(err, specserver.ErrWrongCluster) {
		t.Errorf("hooks on a server of another cluster: %v, want ErrWrongCluster", err)
	}
}

// valueTyped is a typed server whose ClusterID has a value receiver.
type valueTyped struct{ specserver.Wrapper }

func (valueTyped) ClusterID() datatype.ClusterID { return onoffdef.ClusterID }

// TestServerOfValueReceiver (review C-G2 N6): ServerOf reads the cluster
// of a typed server whose ClusterID has a value receiver without going
// through a nil pointer.
func TestServerOfValueReceiver(t *testing.T) {
	t.Parallel()
	d, err := NewOnOffLight(context.Background(), testOptions("server-of-value"))
	if err != nil {
		t.Fatal(err)
	}
	if s, err := ServerOf[valueTyped](d.Device); err != nil || s.Underlying() != d.Server(onoffdef.ClusterID) {
		t.Errorf("ServerOf with a value receiver: %v, %v", s, err)
	}
}
