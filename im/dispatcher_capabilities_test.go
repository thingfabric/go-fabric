// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// testCapabilities is the part of a [Dispatcher] a test fake does not
// model, embedded beside its Read, Write and Invoke — the in-package twin
// of paritytest.DispatcherCapabilities: an access check that grants
// nothing, the default privileges, the generated schema's timed commands,
// every concrete path existing and no DataVersion.
type testCapabilities struct{}

// CheckACL grants nothing.
func (testCapabilities) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusUnsupportedAccess
}

// MinReadPrivilege is View.
func (testCapabilities) MinReadPrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.AttributeID) datatype.Privilege {
	return privilegeView
}

// MinWritePrivilege is Operate.
func (testCapabilities) MinWritePrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.AttributeID) datatype.Privilege {
	return privilegeOperate
}

// MinInvokePrivilege is Operate.
func (testCapabilities) MinInvokePrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.CommandID) datatype.Privilege {
	return privilegeOperate
}

// IsTimedCommand is the generated schema's verdict.
func (testCapabilities) IsTimedCommand(_ datatype.EndpointNumber, clusterID datatype.ClusterID, cmdID datatype.CommandID) bool {
	return versiontest.Profile().IsTimedInvoke(clusterID, cmdID)
}

// AttributePathStatus answers every path as existing: its value is read at
// its place.
func (testCapabilities) AttributePathStatus(context.Context, contract.Subject, ConcreteAttributePath) contract.Status {
	return contract.StatusSuccess
}

// CommandPathStatus answers every path as existing.
func (testCapabilities) CommandPathStatus(ConcreteCommandPath) contract.Status {
	return contract.StatusSuccess
}

// CurrentDataVersion knows no DataVersion.
func (testCapabilities) CurrentDataVersion(context.Context, datatype.EndpointNumber, datatype.ClusterID) (datatype.DataVersion, bool) {
	return 0, false
}

// DiagnosticsCluster marks no cluster.
func (testCapabilities) DiagnosticsCluster(datatype.ClusterID) bool { return false }

// AttributeFixed marks no attribute.
func (testCapabilities) AttributeFixed(datatype.ClusterID, datatype.AttributeID) bool { return false }

const (
	privilegeView    = datatype.PrivilegeView
	privilegeOperate = datatype.PrivilegeOperate
)

// TestTestCapabilitiesAnswerAsDocumented holds the fake to its comment
// through the two capabilities no production path names as a type of its
// own: every concrete path exists and no DataVersion is known.
func TestTestCapabilitiesAnswerAsDocumented(t *testing.T) {
	var paths AttributePathChecker = testCapabilities{}
	if got := paths.AttributePathStatus(context.Background(), contract.InternalSubject(), ConcreteAttributePath{Endpoint: 1, Cluster: 6, Attribute: 0}); got != contract.StatusSuccess {
		t.Fatalf("AttributePathStatus = %v, want StatusSuccess", got)
	}
	var versions DataVersionReader = testCapabilities{}
	if _, ok := versions.CurrentDataVersion(context.Background(), 1, 6); ok {
		t.Fatal("CurrentDataVersion reports a version, want none")
	}
}
