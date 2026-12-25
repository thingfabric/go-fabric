// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/store"
)

// TestLifecycle: a disabled node does not start
// (ClientNetworkRuntime.ts:41-43); Enable ends that (`enable`,
// ClientNode.ts:295-302 at effbe2151); a closed node does not start.
func TestLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	n := newScriptedNode(t, client.NodeConfig{ID: "peer1"}, func(n *client.Node) { n.OnConnectionStateChanged(func(context.Context, client.ConnectionState) {}) }).node
	if n.ID() != "peer1" || n.ConnectionState() != client.Disconnected || n.ConnectionState().String() != "Disconnected" {
		t.Fatalf("fresh node %q %v", n.ID(), n.ConnectionState())
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Disable(ctx); err != nil || !n.Disabled() {
		t.Fatalf("Disable: %v", err)
	}
	if err := n.Disable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); !errors.Is(err, client.ErrDisabled) {
		t.Fatalf("Start of a disabled node: %v", err)
	}
	if err := n.Enable(ctx); err != nil || n.Disabled() {
		t.Fatalf("Enable: %v", err)
	}
	if err := n.Enable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Erase(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); !errors.Is(err, client.ErrClosed) {
		t.Fatalf("Start of a closed node: %v", err)
	}
	for s, want := range map[client.ConnectionState]string{
		client.Connected: "Connected", client.Reconnecting: "Reconnecting",
		client.WaitingForDeviceDiscovery: "WaitingForDeviceDiscovery", 9: "ConnectionState(9)",
	} {
		if s.String() != want {
			t.Fatalf("%d is %q", s, s.String())
		}
	}
}

// TestSettingsPersisted: the node's settings are stored with its image
// (NetworkClient.ts:497-538) and the next node on the store reads that it
// is disabled; Erase removes them, and a node does not open on malformed
// settings.
func TestSettingsPersisted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &client.MemoryStore{}
	first := newScriptedNode(t, client.NodeConfig{ID: "peer1", Store: st, AutoSubscribe: true, DefaultSubscription: &client.SubscribeOptions{NoFabricFilter: true}}).node
	if err := first.Disable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	second := newScriptedNode(t, client.NodeConfig{ID: "peer1", Store: st}).node
	if !second.Disabled() {
		t.Fatal("disabled was not persisted")
	}
	if err := second.Enable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := second.Erase(ctx); err != nil {
		t.Fatal(err)
	}
	if ids, _ := st.NodeIDs(context.Background()); len(ids) != 0 {
		t.Fatalf("Erase left %v", ids)
	}
	bad := &client.MemoryStore{}
	_ = bad.SaveEntries(context.Background(), "peer1", map[store.SettingKey]map[uint32][]byte{store.Setting("settings"): {0: {0x04, 0x01}}})
	s := newScripted(t)
	if _, err := client.NewNode(context.Background(), client.NodeConfig{ID: "peer1", Store: bad, Interaction: interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})}); err == nil {
		t.Fatal("New loaded malformed settings")
	}
}
