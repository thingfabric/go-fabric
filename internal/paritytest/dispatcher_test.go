// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestDispatcherIsTheFakeDefault pins what a fake that embeds
// paritytest.Dispatcher answers for what it does not model.
func TestDispatcherIsTheFakeDefault(t *testing.T) {
	t.Parallel()
	var d im.Dispatcher = paritytest.Dispatcher{}
	ctx := context.Background()
	peer := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}
	if got := d.CheckACL(ctx, peer, 1, 6, 1); got != contract.StatusUnsupportedAccess {
		t.Errorf("CheckACL = %v, want UnsupportedAccess", got)
	}
	if d.MinReadPrivilege(1, 6, 0) != 1 || d.MinWritePrivilege(1, 6, 0) != 3 || d.MinInvokePrivilege(1, 6, 0) != 3 {
		t.Error("privileges are not View, Operate, Operate")
	}
	if got, want := d.IsTimedCommand(0, 0x0101, 0x00), versiontest.Profile().IsTimedInvoke(0x0101, 0x00); got != want {
		t.Errorf("IsTimedCommand = %v, want the schema's %v", got, want)
	}
	if got := d.Version(); got != versiontest.Profile() {
		t.Errorf("Version = Matter %s, want the tests' %s", got.Line(), versiontest.Profile().Line())
	}
	path := im.ConcreteAttributePath{Endpoint: 1, Cluster: 6, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	cmd := im.ConcreteCommandPath{Endpoint: 1, Cluster: 6}
	if d.AttributePathStatus(ctx, peer, path) != contract.StatusSuccess || d.CommandPathStatus(cmd) != contract.StatusSuccess {
		t.Error("a path does not exist")
	}
	if _, ok := d.CurrentDataVersion(ctx, 1, 6); ok {
		t.Error("a DataVersion is known")
	}
	if d.DiagnosticsCluster(0x0033) || d.AttributeFixed(6, 0) {
		t.Error("a cluster is marked diagnostics, or an attribute fixed")
	}
	if d.Read(ctx, peer, path) != nil || d.Write(ctx, peer, path, im.AttributeValue{}) != nil {
		t.Error("read or wrote something")
	}
	if got := d.Invoke(ctx, peer, cmd, nil); got.Status != contract.StatusUnsupportedCommand {
		t.Errorf("Invoke = %v, want UnsupportedCommand", got.Status)
	}
}
