// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAPeerIsAnsweredAfterTheReportOfItsLevel: LevelControl decides the report
// of CurrentLevel in a call behind the change, so a command whose change another
// goroutine tells is not answered before that report was told as well.
func TestAPeerIsAnsweredAfterTheReportOfItsLevel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, err := levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), CurrentLevel: new(uint8(10))})
		if err != nil {
			t.Fatal(err)
		}
		host, report := make(chan struct{}), make(chan struct{})
		srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
			if c.Origin == contract.OriginHostSet {
				<-host
			}
		})
		reported := 0
		srv.OnAttributeReport(func(_ context.Context, c contract.Change) {
			if c.Origin != contract.OriginHostSet && len(c.Attributes) == 1 && c.Attributes[0] == lvldef.AttrCurrentLevel {
				<-report
				reported++
			}
		})
		d := NewTopologyDispatcher(&Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{
			{Version: versiontest.Profile(), ID: 0},
			{Version: versiontest.Profile(), ID: 1, DeviceType: 0x0101, FriendlyName: "L", SourceKey: StringKey("l"), Source: deviceTypeSource{dt: 0x0101, servers: []contract.ClusterServer{srv}}},
		}})
		d.SetACLLister(UnenforcedACL{})

		go func() { _ = srv.SetAttributes(t.Context(), specbase.Values{lvldef.AttrCurrentLevel: uint8(20)}) }()
		synctest.Wait()
		answered := false
		go func() {
			path := im.ConcreteCommandPath{Endpoint: 1, Cluster: lvldef.ClusterID, Command: lvldef.CmdMoveToLevel}
			got := d.Invoke(contract.WithSubject(t.Context(), settlePeer), settlePeer, path, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: spec.ValueOf(uint16(0))}).Status
			if got != contract.StatusSuccess {
				t.Errorf("MoveToLevel: %v", got)
			}
			answered = true
		}()
		synctest.Wait()
		close(host)
		synctest.Wait()
		if answered {
			t.Error("answered before the report of its level was told")
		}
		close(report)
		synctest.Wait()
		if !answered || reported == 0 {
			t.Errorf("answered %v with %d reports of the level", answered, reported)
		}
	})
}
