// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// testCapabilities is the part of a [Dispatcher] a test fake does not
// model, embedded beside its Read, Write and Invoke — the in-package twin
// of paritytest.DispatcherCapabilities: an access check that grants
// nothing, the default privileges, the generated schema's timed commands,
// every concrete path existing and no DataVersion.
type testCapabilities struct{}

// CheckACL grants nothing.
func (testCapabilities) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, uint8) StatusCode {
	return StatusUnsupportedAccess
}

// MinReadPrivilege is View.
func (testCapabilities) MinReadPrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.AttributeID) uint8 {
	return privilegeView
}

// MinWritePrivilege is Operate.
func (testCapabilities) MinWritePrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.AttributeID) uint8 {
	return privilegeOperate
}

// MinInvokePrivilege is Operate.
func (testCapabilities) MinInvokePrivilege(datatype.EndpointNumber, datatype.ClusterID, datatype.CommandID) uint8 {
	return privilegeOperate
}

// IsTimedCommand is the generated schema's verdict.
func (testCapabilities) IsTimedCommand(_ datatype.EndpointNumber, clusterID datatype.ClusterID, cmdID datatype.CommandID) bool {
	return schema.IsTimedInvoke(clusterID, cmdID)
}

// AttributePathStatus answers every path as existing: its value is read at
// its place.
func (testCapabilities) AttributePathStatus(context.Context, contract.Subject, ConcreteAttributePath) StatusCode {
	return StatusSuccess
}

// CommandPathStatus answers every path as existing.
func (testCapabilities) CommandPathStatus(ConcreteCommandPath) StatusCode {
	return StatusSuccess
}

// CurrentDataVersion knows no DataVersion.
func (testCapabilities) CurrentDataVersion(context.Context, datatype.EndpointNumber, datatype.ClusterID) (datatype.DataVersion, bool) {
	return 0, false
}

const (
	privilegeView    uint8 = 1
	privilegeOperate uint8 = 3
)

// TestTestCapabilitiesAnswerAsDocumented holds the fake to its comment
// through the two capabilities no production path names as a type of its
// own: every concrete path exists and no DataVersion is known.
func TestTestCapabilitiesAnswerAsDocumented(t *testing.T) {
	var paths AttributePathChecker = testCapabilities{}
	if got := paths.AttributePathStatus(context.Background(), contract.InternalSubject(), ConcreteAttributePath{Endpoint: 1, Cluster: 6, Attribute: 0}); got != StatusSuccess {
		t.Fatalf("AttributePathStatus = %v, want StatusSuccess", got)
	}
	var versions DataVersionReader = testCapabilities{}
	if _, ok := versions.CurrentDataVersion(context.Background(), 1, 6); ok {
		t.Fatal("CurrentDataVersion reports a version, want none")
	}
}
