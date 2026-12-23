// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"slices"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	"thingfabric.dev/go-fabric/contract"
)

// TestCoreDescriptionsAreBuiltOnce (decision A36): the dispatcher asks a
// server for its description several times per attribute, so the
// hand-written descriptions of AccessControl, OperationalCredentials,
// GroupKeyManagement and Groupcast are built once and answered without
// allocating; AccessControl's follows its auxiliary feature. Not parallel:
// testing.AllocsPerRun refuses a parallel test.
func TestCoreDescriptionsAreBuiltOnce(t *testing.T) {
	acl := &AccessControl{}
	servers := map[string]contract.ClusterServer{
		"AccessControl":          acl,
		"OperationalCredentials": &OperationalCredentials{},
		"GroupKeyManagement":     &GroupKeyManagement{},
		"Groupcast":              &Groupcast{},
	}
	for name, srv := range servers {
		if n := testing.AllocsPerRun(20, func() { _ = srv.MatterDescribe() }); n != 0 {
			t.Errorf("%s.MatterDescribe allocates %v times per call, want 0", name, n)
		}
	}
	if slices.Contains(acl.MatterDescribe().Attributes, acldef.AttrAuxiliaryAcl) {
		t.Error("AccessControl without an auxiliary source lists AuxiliaryACL")
	}
	acl.auxSource = struct{ AuxiliaryACLSource }{}
	if d := acl.MatterDescribe(); !slices.Contains(d.Attributes, acldef.AttrAuxiliaryAcl) || !slices.Contains(d.Events, accessControlEventAuxiliaryAccessUpd) {
		t.Errorf("AccessControl with an auxiliary source: attributes %v, events %v", d.Attributes, d.Events)
	}
}
