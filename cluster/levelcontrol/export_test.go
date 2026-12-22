// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol

import lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"

// PlainOf is a generated request a LevelSource receives as the plain
// request its payload shares (a WithOnOff request as its plain form), so
// tests compare one type per payload; any other value is returned as it is.
func PlainOf(req any) any {
	switch r := req.(type) {
	case lvldef.MoveToLevelWithOnOffRequest:
		return lvldef.MoveToLevelRequest(r)
	case lvldef.MoveWithOnOffRequest:
		return lvldef.MoveRequest(r)
	case lvldef.StepWithOnOffRequest:
		return lvldef.StepRequest(r)
	case lvldef.StopWithOnOffRequest:
		return lvldef.StopRequest(r)
	default:
		return req
	}
}
