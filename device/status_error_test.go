// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestHostStatusError: a host handler's contract.StatusError reaches the
// controller as its status — TIMEOUT for a late Toggle, FAILURE with a
// cluster status for On, CONSTRAINT_ERROR for a vetoed write — where any
// other error answers FAILURE.
func TestHostStatusError(t *testing.T) {
	t.Parallel()
	clusterStatus := uint8(0x42)
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light"), Name: "light"},
		onoffdef.Declare{
			HandleToggle: func(context.Context, onoffdef.ToggleRequest) (struct{}, error) {
				return struct{}{}, contract.StatusError{Status: contract.StatusTimeout, Message: "the device did not answer"}
			},
			HandleOn: func(context.Context, onoffdef.OnRequest) (struct{}, error) {
				return struct{}{}, &contract.StatusError{Status: contract.StatusFailure, ClusterStatus: &clusterStatus}
			},
			HandleOff: func(context.Context, onoffdef.OffRequest) (struct{}, error) {
				return struct{}{}, errors.New("plain")
			},
			OnWrite: func(context.Context, onoffdef.State, datatype.AttributeID) error {
				return contract.StatusError{Status: contract.StatusConstraintError}
			},
		})
	if err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{light}}})
	ep, _ := light.EndpointNumber()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, tc := range []struct {
		cmd           datatype.CommandID
		fields        spec.Encodable
		status        contract.Status
		clusterStatus *uint8
	}{
		{onoffdef.CmdToggle, onoffdef.ToggleRequest{}, contract.StatusTimeout, nil},
		{onoffdef.CmdOn, onoffdef.OnRequest{}, contract.StatusFailure, &clusterStatus},
		{onoffdef.CmdOff, onoffdef.OffRequest{}, contract.StatusFailure, nil},
	} {
		_, err := fabrictest.Invoke(ctx, pair, ep, spec.CustomRequest{Cluster: onoffdef.ClusterID, Command: tc.cmd, Fields: tc.fields})
		var se *client.StatusError
		if !errors.As(err, &se) || se.Status != tc.status || (se.ClusterStatus == nil) != (tc.clusterStatus == nil) ||
			(se.ClusterStatus != nil && *se.ClusterStatus != *tc.clusterStatus) {
			t.Fatalf("command 0x%02X: %v, want status 0x%02X cluster status %v", tc.cmd, err, uint8(tc.status), tc.clusterStatus)
		}
	}
	err = fabrictest.Write(ctx, pair, client.AttributeAt(ep, onoffdef.ClusterID, onoffdef.AttrOnTime), spec.Uint16(10))
	var se *client.StatusError
	if !errors.As(err, &se) || se.Status != contract.StatusConstraintError {
		t.Fatalf("a vetoed write: %v, want CONSTRAINT_ERROR", err)
	}
}
