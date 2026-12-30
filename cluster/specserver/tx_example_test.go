// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// filterMonitor is a server a package outside the module's cluster tree
// builds on the public runtime: its own setters, which each store a part
// of the state, applied to one host set.
type filterMonitor struct{ srv *specserver.Server }

func (f filterMonitor) setCondition(tx *specserver.Tx, condition uint8) error {
	return tx.SetAttributes(contract.OriginHostSet, hepa.Patch{Condition: &condition})
}

func (f filterMonitor) setChangedAt(tx *specserver.Tx, at uint32) error {
	return tx.SetAttributes(contract.OriginHostSet, hepa.Patch{LastChangedTime: new(spec.ValueOf(at))})
}

// Replaced is the host's one set: the filter was replaced at at — both
// setters' stores committed as one change and one data-version advance.
func (f filterMonitor) Replaced(at uint32) error {
	tx := f.srv.Begin(context.Background())
	defer tx.Commit()
	if err := f.setCondition(tx, 100); err != nil {
		return err
	}
	return f.setChangedAt(tx, at)
}

// A server outside the cluster tree commits a host set made by two of its
// setters once: one change, one data-version advance.
func ExampleServer_Begin() {
	srv, err := specserver.New(hepa.Definition(versiontest.Profile()), specserver.Selection{
		Features:   uint32(hepa.FeatureCondition),
		Attributes: []datatype.AttributeID{hepa.AttrLastChangedTime},
	}, specserver.Config{Unimplemented: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	v0 := srv.MatterDataVersion()
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		fmt.Printf("told %v, data version +%d\n", c.Attributes, srv.MatterDataVersion()-v0)
	})()
	if err := (filterMonitor{srv}).Replaced(1000); err != nil {
		fmt.Println(err)
	}
	// Output: told [0 4], data version +1
}
