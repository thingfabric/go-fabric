// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bdx

import "testing"

// TestRegisterRefusesAReleasedRegistration holds the window between admit
// and register shut: a registration released after admit read it is
// answered as an unknown scope, never started under (BdxProtocol.ts:185-226,
// :286 at effbe2151 has no await between the lookup and the registration).
func TestRegisterRefusesAReleasedRegistration(t *testing.T) {
	t.Parallel()
	r := NewResponder(nil)
	peer := Peer{FabricIndex: 1, NodeID: 7, SessionID: 3}
	session := func() *ServerSession {
		return &ServerSession{peer: peer, scope: "ota", init: Init{FileDesignator: []byte("ota/data")}}
	}

	reg := r.EnablePeerForScope(peer, "ota", nil, ScopeConfig{})
	if reg == nil {
		t.Fatal("registration refused")
	}
	if err := r.register(session(), reg); err != nil {
		t.Fatalf("live registration refused: %v", err)
	}

	r2 := NewResponder(nil)
	released := r2.EnablePeerForScope(peer, "ota", nil, ScopeConfig{})
	released.Release()
	err := r2.register(session(), released)
	be, ok := AsError(err)
	if !ok || be.Code != StatusFileDesignatorUnknown {
		t.Fatalf("released registration: got %v, want FileDesignatorUnknown", err)
	}

	r3 := NewResponder(nil)
	first := r3.EnablePeerForScope(peer, "ota", nil, ScopeConfig{})
	first.Release()
	again := r3.EnablePeerForScope(peer, "ota", nil, ScopeConfig{})
	if err := r3.register(session(), first); err == nil {
		t.Fatal("a stale registration started beside its successor")
	}
	if err := r3.register(session(), again); err != nil {
		t.Fatalf("successor refused: %v", err)
	}
}
