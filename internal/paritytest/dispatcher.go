// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// DispatcherCapabilities is the part of an [im.Dispatcher] a test fake
// does not model, embedded beside its Read, Write and Invoke: an access
// check that grants nothing, the default privileges (View to read,
// Operate to write and invoke), the generated schema's timed commands,
// every concrete path existing and no DataVersion. A fake that models one
// of them declares the method itself, which the embedded one does not
// shadow. Test support only: a production dispatcher states each check.
type DispatcherCapabilities struct{}

// CheckACL grants nothing.
func (DispatcherCapabilities) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusUnsupportedAccess
}

// MinReadPrivilege is View.
func (DispatcherCapabilities) MinReadPrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.AttributeID) datatype.Privilege {
	return privilegeView
}

// MinWritePrivilege is Operate.
func (DispatcherCapabilities) MinWritePrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.AttributeID) datatype.Privilege {
	return privilegeOperate
}

// MinInvokePrivilege is Operate.
func (DispatcherCapabilities) MinInvokePrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.CommandID) datatype.Privilege {
	return privilegeOperate
}

// IsTimedCommand is the generated schema's verdict.
func (DispatcherCapabilities) IsTimedCommand(_ datatype.EndpointNumber, clusterID datatype.ClusterID, cmdID datatype.CommandID) bool {
	return versiontest.Profile().IsTimedInvoke(clusterID, cmdID)
}

// AttributePathStatus answers every path as existing: its value is read at
// its place.
func (DispatcherCapabilities) AttributePathStatus(context.Context, contract.Subject, im.ConcreteAttributePath) contract.Status {
	return contract.StatusSuccess
}

// CommandPathStatus answers every path as existing.
func (DispatcherCapabilities) CommandPathStatus(im.ConcreteCommandPath) contract.Status {
	return contract.StatusSuccess
}

// CurrentDataVersion knows no DataVersion.
func (DispatcherCapabilities) CurrentDataVersion(context.Context, datatype.EndpointNumber, datatype.ClusterID) (datatype.DataVersion, bool) {
	return 0, false
}

// DiagnosticsCluster marks no cluster.
func (DispatcherCapabilities) DiagnosticsCluster(datatype.ClusterID) bool { return false }

// AttributeFixed marks no attribute.
func (DispatcherCapabilities) AttributeFixed(datatype.ClusterID, datatype.AttributeID) bool {
	return false
}

const (
	privilegeView    = datatype.PrivilegeView
	privilegeOperate = datatype.PrivilegeOperate
)

// Dispatcher is an [im.Dispatcher] that serves nothing — no attribute, no
// write, no command — with the [DispatcherCapabilities] of a fake: the
// base a test fake embeds to declare only the methods it models.
type Dispatcher struct{ DispatcherCapabilities }

// Read reads nothing.
func (Dispatcher) Read(context.Context, contract.Subject, im.ConcreteAttributePath) []im.ReadResult {
	return nil
}

// Version is [versiontest.Profile].
func (Dispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

// Write writes nothing.
func (Dispatcher) Write(context.Context, contract.Subject, im.ConcreteAttributePath, im.AttributeValue) []im.WriteResult {
	return nil
}

// Invoke serves no command.
func (Dispatcher) Invoke(_ context.Context, _ contract.Subject, path im.ConcreteCommandPath, _ any) im.InvokeResult {
	return im.InvokeResult{Path: path, Status: contract.StatusUnsupportedCommand}
}

var _ im.Dispatcher = Dispatcher{}
