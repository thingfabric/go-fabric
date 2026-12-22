// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// illegalIDServer is a host server that lists the attributes it serves.
type illegalIDServer struct {
	hostServer
	attrs []datatype.AttributeID
}

// MatterDescribe implements [contract.ClusterServer].
func (l *illegalIDServer) MatterDescribe() contract.ClusterDescription {
	d := l.hostServer.MatterDescribe()
	d.Attributes = l.attrs
	return d
}

// TestValidatedElementsHostedParityMatterJS ports matter.js
// packages/node/test/behavior/cluster/ValidatedElementsTest.ts:655-668 at
// effbe2151, "fails endpoint initialization for a hosted cluster with an
// illegal ID": a device whose host server serves the attribute 0xFFF15000
// — suffix 0x5000, above the 0x4FFF an attribute suffix may take — is not
// built, and the error names the id; the same server with a legal
// attribute is.
func TestValidatedElementsHostedParityMatterJS(t *testing.T) {
	t.Parallel()
	illegal := &illegalIDServer{hostServer: hostServer{id: 0xFFF1_FC01}, attrs: []datatype.AttributeID{0x0000, 0xFFF1_5000}}
	_, err := NewOnOffLight(context.Background(), testOptions("lamp"), HostServer(illegal))
	if !errors.Is(err, ErrConfiguration) || !errors.Is(err, spec.ErrIllegalID) {
		t.Fatalf("err = %v, want ErrConfiguration wrapping spec.ErrIllegalID", err)
	}
	if !strings.Contains(err.Error(), "attribute 0xFFF15000") || !strings.Contains(err.Error(), "invalid attribute ID 0xfff15000") {
		t.Errorf("%q does not name the attribute", err)
	}
	legal := &illegalIDServer{hostServer: hostServer{id: 0xFFF1_FC01}, attrs: []datatype.AttributeID{0x0000, 0xFFF1_4FFF}}
	if _, err := NewOnOffLight(context.Background(), testOptions("lamp"), HostServer(legal)); err != nil {
		t.Errorf("legal ids refused: %v", err)
	}
	if _, err := NewOnOffLight(context.Background(), testOptions("lamp"), HostServer(&hostServer{id: 0xFFF1_0001})); !errors.Is(err, spec.ErrIllegalID) {
		t.Errorf("illegal cluster id: %v, want spec.ErrIllegalID", err)
	}
}
