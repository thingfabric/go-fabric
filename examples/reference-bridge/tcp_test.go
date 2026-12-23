// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"testing"

	"thingfabric.dev/go-fabric/node"
)

// TestParseTCPFlag mirrors matter.js NetworkServer.ts:276-291
// resolveTcpConfig (at effbe2151): true → both, false / unset → none, else the roles.
func TestParseTCPFlag(t *testing.T) {
	cases := map[string]node.TCPConfig{
		"true":               {Incoming: true, Outgoing: true},
		"false":              {},
		"":                   {},
		"incoming":           {Incoming: true},
		"outgoing":           {Outgoing: true},
		"incoming,outgoing":  {Incoming: true, Outgoing: true},
		"outgoing, incoming": {Incoming: true, Outgoing: true},
	}
	for in, want := range cases {
		got, err := parseTCPFlag(in)
		if err != nil || got != want {
			t.Errorf("parseTCPFlag(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	if _, err := parseTCPFlag("server"); err == nil {
		t.Error("parseTCPFlag accepted an unknown role")
	}
}
