// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spectest_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// hostSnapshot is the snapshot a host's definitions are generated from in the
// generator's test.
const hostSnapshot = "../../../script/clustergen/testdata/host/custom.json"

// TestCustomChecks: the checks of the clusters and extensions a host brings
// accept what its snapshot states and report a cluster it does not have, a
// changed element, one that is missing and one the standard cluster has.
func TestCustomChecks(t *testing.T) {
	t.Parallel()
	dimmed := spec.Attribute{
		ID: 0xFFF20001, Name: "AcmeDimmedLevel", Type: spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8},
		Conformance: schema.Conformance{Text: "O", Op: schema.ConfOptional},
		Access:      spec.Access{RW: spec.RWReadWrite, Read: datatype.PrivilegeView, Write: datatype.PrivilegeOperate},
	}
	extension := func(attrs ...spec.Attribute) *spec.Extension {
		return &spec.Extension{Cluster: onoffdef.ClusterID, Name: onoffdef.Name, Attributes: attrs}
	}
	spectest.CheckCustomExtension(t, hostSnapshot, extension(dimmed))

	missing := &recorder{TB: t}
	spectest.CheckCustomExtension(missing, hostSnapshot, extension())
	wantReport(t, "a missing element", missing.errs, "AcmeDimmedLevel missing")
	standard := &recorder{TB: t}
	spectest.CheckCustomExtension(standard, hostSnapshot, extension(dimmed, *onoffdef.Definition(versiontest.Profile()).Attribute(onoffdef.AttrOnOff)))
	wantReport(t, "an element of the standard cluster", standard.errs, "the standard cluster has the attribute 0x0000")

	changed := &recorder{TB: t}
	spectest.CheckCustomDefinition(changed, hostSnapshot, &spec.Cluster{ID: 0xFFF1FC20, Name: "AcmeLampCluster", Revision: 1})
	wantReport(t, "another revision", changed.errs, "rev 1 base \"\", snapshot AcmeLampCluster rev 2")
}
