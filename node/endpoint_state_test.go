// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/store"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
)

// The store-error rule for the endpoint state (review II, D-store-4,
// R2-P5-apinode-11, R2-P5-port-16; store/doc.go): a change a controller
// causes is stored with the change, and a refused store answers FAILURE
// with the old value served.

const (
	bdbiCluster   = 0x0039
	bdbiNodeLabel = 0x0005
)

// sceneInvoke runs a ScenesManagement command on ep as fabric 1.
func sceneInvoke(t *testing.T, n *node.Node, ep datatype.EndpointNumber, cmd datatype.CommandID, fields any) im.InvokeResult {
	t.Helper()
	ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	return endpoint.NewTopologyDispatcher(n.Bridge().Topology()).Invoke(ctx, contract.SubjectOf(ctx), im.ConcreteCommandPath{Endpoint: ep, Cluster: scenesdef.ClusterID, Command: cmd}, fields)
}

// sceneStatus is a scene command's answer: the IM status when it failed
// there, the response's status otherwise.
func sceneStatus(r im.InvokeResult) contract.Status {
	if r.Status != contract.StatusSuccess {
		return r.Status
	}
	switch resp := r.Response.(type) {
	case scenesdef.AddSceneResponse:
		return resp.Status
	case scenesdef.ViewSceneResponse:
		return resp.Status
	case scenesdef.StoreSceneResponse:
		return resp.Status
	}
	return r.Status
}

// lightNode starts a node over st with one OnOffLight, whose device type
// mandates ScenesManagement, and returns its endpoint.
func lightNode(t *testing.T, st *refusingKeys) (n *node.Node, ep datatype.EndpointNumber) {
	t.Helper()
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	n = newNode(t, cfg)
	if err := n.Aggregator().Add(t.Context(), light(t, "lamp", nil)); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ep, ok := endpointOf(t, n, "lamp")
	if !ok {
		t.Fatal("the light is not served")
	}
	return n, ep
}

const (
	scenesCmdViewScene  = 0x01
	scenesCmdStoreScene = 0x04
)

// TestRefusedSceneSaveAnswersFailureAndKeepsTheTable: a StoreScene whose
// table the store refuses answers FAILURE, and the table keeps what it
// held — the refused scene is not served, the stored one still is.
func TestRefusedSceneSaveAnswersFailureAndKeepsTheTable(t *testing.T) {
	t.Parallel()
	st := &refusingKeys{Port: memstore.New(), keys: []string{"scenes."}}
	n, ep := lightNode(t, st)
	if s := sceneStatus(sceneInvoke(t, n, ep, scenesCmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 1})); s != contract.StatusSuccess {
		t.Fatalf("StoreScene 1 with the store working: %v", s)
	}
	stored, _, _ := st.GetSetting(t.Context(), store.Setting("scenes.lamp"))
	st.refuse.Store(true)
	if s := sceneStatus(sceneInvoke(t, n, ep, scenesCmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 2})); s != contract.StatusFailure {
		t.Fatalf("StoreScene 2 with the store refusing: %v, want FAILURE", s)
	}
	st.refuse.Store(false)
	if s := sceneStatus(sceneInvoke(t, n, ep, scenesCmdViewScene, scenesdef.ViewSceneRequest{SceneId: 2})); s != contract.StatusNotFound {
		t.Errorf("ViewScene of the refused scene: %v, want NOT_FOUND", s)
	}
	if s := sceneStatus(sceneInvoke(t, n, ep, scenesCmdViewScene, scenesdef.ViewSceneRequest{SceneId: 1})); s != contract.StatusSuccess {
		t.Errorf("ViewScene of the stored scene: %v, want SUCCESS", s)
	}
	if now, _, _ := st.GetSetting(t.Context(), store.Setting("scenes.lamp")); now != stored {
		t.Errorf("stored table moved by the refused StoreScene: %q, want %q", now, stored)
	}
}

// TestRefusedBridgedNodeLabelSaveAnswersFailure: a controller's write of a
// bridged endpoint's NodeLabel the store refuses answers FAILURE, and the
// endpoint keeps serving the label it had.
func TestRefusedBridgedNodeLabelSaveAnswersFailure(t *testing.T) {
	t.Parallel()
	st := &refusingKeys{Port: memstore.New(), keys: []string{"bridged_node_label."}}
	n, ep := lightNode(t, st)
	path := attrPath(ep, bdbiCluster, bdbiNodeLabel)
	if s := dispatchWrite(t, n, path, "kept"); s != contract.StatusSuccess {
		t.Fatalf("NodeLabel write with the store working: %v", s)
	}
	st.refuse.Store(true)
	if s := dispatchWrite(t, n, path, "refused"); s != contract.StatusFailure {
		t.Fatalf("NodeLabel write with the store refusing: %v, want FAILURE", s)
	}
	if got := dispatchRead(t, n, path); got != "kept" {
		t.Errorf("NodeLabel after the refused write = %s, want kept", got)
	}
	if v, _, _ := st.Port.GetSetting(t.Context(), store.Setting("bridged_node_label.lamp")); v != "kept" {
		t.Errorf("stored NodeLabel %q, want kept", v)
	}
}

// TestFailedSceneLoadDoesNotOverwriteTheStoredTable: a scene table the
// store cannot read at the endpoint's first dispatch stays unloaded — a
// StoreScene answers FAILURE and stores nothing over the stored table —
// and once the store reads again the stored scenes are there and a new
// one joins them.
func TestFailedSceneLoadDoesNotOverwriteTheStoredTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &refusingKeys{Port: memstore.New(), keys: []string{"scenes."}}
	n, ep := lightNode(t, st)
	if s := sceneStatus(sceneInvoke(t, n, ep, scenesCmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 1})); s != contract.StatusSuccess {
		t.Fatalf("StoreScene 1: %v", s)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	stored, _, _ := st.Port.GetSetting(ctx, store.Setting("scenes.lamp"))

	st.refuseRead.Store(true)
	again, ep := lightNode(t, st)
	if s := sceneStatus(sceneInvoke(t, again, ep, scenesCmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 2})); s != contract.StatusFailure {
		t.Fatalf("StoreScene on a table the store could not load: %v, want FAILURE", s)
	}
	if now, _, _ := st.Port.GetSetting(ctx, store.Setting("scenes.lamp")); now != stored {
		t.Fatalf("the stored table after the unloaded StoreScene = %q, want %q", now, stored)
	}
	st.refuseRead.Store(false)
	if s := sceneStatus(sceneInvoke(t, again, ep, scenesCmdViewScene, scenesdef.ViewSceneRequest{SceneId: 1})); s != contract.StatusSuccess {
		t.Fatalf("ViewScene of the stored scene once the store reads again: %v", s)
	}
	if s := sceneStatus(sceneInvoke(t, again, ep, scenesCmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 2})); s != contract.StatusSuccess {
		t.Fatalf("StoreScene 2 once the store reads again: %v", s)
	}
	if s := sceneStatus(sceneInvoke(t, again, ep, scenesCmdViewScene, scenesdef.ViewSceneRequest{SceneId: 1})); s != contract.StatusSuccess {
		t.Errorf("scene 1 after scene 2 joined it: %v", s)
	}
}
