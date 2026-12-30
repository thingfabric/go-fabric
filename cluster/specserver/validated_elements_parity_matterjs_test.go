// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// Parity with matter.js
// packages/node/test/behavior/cluster/ValidatedElementsTest.ts at
// 2fc8945be. matter.js builds a behavior class from a schema and reads
// which elements it implements (makeCluster, makeBehaviorType,
// ValidatedElementsTest.ts:20-172);
// the Go counterpart is a synthetic spec.Cluster, the optional elements a
// server declares (specserver.Selection) and the command handlers it registers
// (specserver.Config). An element whose conformance names another
// element is present when the server declares it.

// veCluster is makeCluster (ValidatedElementsTest.ts:20-87): commands and attributes of
// the given conformance, features FT (bit 0) and OT (bit 1).
func veCluster(t *testing.T, commands, attributes map[string]veElement) *spec.Cluster {
	t.Helper()
	def := &spec.Cluster{
		ID: 0xFFF1_FC01, Name: "TestCluster", Revision: 1,
		Features: []spec.Feature{
			{Name: "FT", Title: "Feature", Bit: 0, Conformance: op(schema.ConfOptional)},
			{Name: "OT", Title: "Other", Bit: 1, Conformance: op(schema.ConfOptional)},
		},
	}
	for _, n := range sortedKeys(attributes) {
		e := attributes[n]
		def.Attributes = append(def.Attributes, spec.Attribute{
			ID: datatype.AttributeID(e.id), Name: n, Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: specConformance(t, e.conformance),
			Access: spec.Access{RW: spec.RWRead, Read: datatype.PrivilegeView},
		})
	}
	for _, n := range sortedKeys(commands) {
		e := commands[n]
		dir := spec.Request
		if e.response {
			dir = spec.Response
		}
		c := spec.Command{ID: datatype.CommandID(e.id), Name: n, Direction: dir, Conformance: specConformance(t, e.conformance), Access: spec.Access{Write: datatype.PrivilegeOperate}}
		if !e.response {
			c.Response = "status"
		}
		def.Commands = append(def.Commands, c)
	}
	return def
}

type veElement struct {
	id          uint32
	conformance string
	response    bool
}

func sortedKeys(m map[string]veElement) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b string) int { return int(m[a].id) - int(m[b].id) })
	return out
}

func TestValidatedElementsParityMatterJS(t *testing.T) {
	t.Parallel()
	const cmdA, cmdB, cmdC, cmdD = 1, 2, 3, 4

	// ValidatedElementsTest.ts:217-251: CmdB "CmdA, O" with CmdA disallowed falls back to O.
	fallback := func(t *testing.T) *spec.Cluster {
		t.Helper()
		return veCluster(t, map[string]veElement{"CmdA": {id: cmdA, conformance: "X"}, "CmdB": {id: cmdB, conformance: "CmdA, O"}}, nil)
	}
	t.Run("optional fallback when dep absent and element implemented", func(t *testing.T) {
		t.Parallel()
		inst, err := specserver.NewElements(fallback(t), specserver.Selection{Commands: []datatype.CommandID{cmdB}})
		if err != nil || !inst.Accepts(cmdB) {
			t.Fatalf("Accepts(CmdB) = %v, err %v", err == nil && inst.Accepts(cmdB), err)
		}
	})
	t.Run("optional fallback when dep absent and element not implemented", func(t *testing.T) {
		t.Parallel()
		inst, err := specserver.NewElements(fallback(t), specserver.Selection{})
		if err != nil || inst.Accepts(cmdB) {
			t.Fatalf("CmdB present or err %v", err)
		}
	})

	// ValidatedElementsTest.ts:253-289: a cyclic pair "CmdB, O" / "CmdA, O".
	cyclic := func(t *testing.T) *spec.Cluster {
		t.Helper()
		return veCluster(t, map[string]veElement{"CmdA": {id: cmdA, conformance: "CmdB, O"}, "CmdB": {id: cmdB, conformance: "CmdA, O"}}, nil)
	}
	t.Run("cyclic pair both implemented", func(t *testing.T) {
		t.Parallel()
		inst, err := specserver.NewElements(cyclic(t), specserver.Selection{Commands: []datatype.CommandID{cmdA, cmdB}})
		if err != nil || !inst.Accepts(cmdA) || !inst.Accepts(cmdB) {
			t.Fatalf("pair not both present (err %v)", err)
		}
	})
	t.Run("cyclic pair neither implemented", func(t *testing.T) {
		t.Parallel()
		inst, err := specserver.NewElements(cyclic(t), specserver.Selection{})
		if err != nil || inst.Accepts(cmdA) || inst.Accepts(cmdB) {
			t.Fatalf("pair present (err %v)", err)
		}
	})

	// ValidatedElementsTest.ts:329-355: OperationalState's Pause/Resume/Stop/Start, every one
	// implemented.
	t.Run("OperationalState-like scenario", func(t *testing.T) {
		t.Parallel()
		def := veCluster(t, map[string]veElement{
			"Pause": {id: 1, conformance: "Resume, O"}, "Resume": {id: 2, conformance: "Pause, O"},
			"Stop": {id: 3, conformance: "M"}, "Start": {id: 4, conformance: "Stop"},
			"OperationalCommandResponse": {id: 5, conformance: "Pause | Stop | Start | Resume", response: true},
		}, nil)
		handlers := map[datatype.CommandID]specserver.CommandHandler{1: noop, 2: noop, 3: noop, 4: noop}
		srv, err := specserver.New(def, specserver.Selection{Commands: []datatype.CommandID{1, 2, 4}}, specserver.Config{Handlers: handlers})
		if err != nil {
			t.Fatal(err)
		}
		if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{1, 2, 3, 4}) {
			t.Errorf("AcceptedCommandList %v", got)
		}
	})

	// ValidatedElementsTest.ts:357-374: a mandatory command left as Behavior.unimplemented is a
	// warning, not fatal — the Go stub (Config.Unimplemented), which
	// UnimplementedMandatoryCommands names and the device-type validator
	// reports (ViolationUnimplemented).
	t.Run("errors when mandatory element not implemented", func(t *testing.T) {
		t.Parallel()
		def := veCluster(t, map[string]veElement{"CmdA": {id: cmdA, conformance: "M"}, "CmdB": {id: cmdB, conformance: "M"}}, nil)
		srv, err := specserver.New(def, specserver.Selection{}, specserver.Config{Unimplemented: true, Handlers: map[datatype.CommandID]specserver.CommandHandler{cmdA: noop}})
		if err != nil {
			t.Fatalf("a stub is fatal: %v", err)
		}
		if got := srv.UnimplementedMandatoryCommands(); !slices.Equal(got, []datatype.CommandID{cmdB}) {
			t.Errorf("unimplemented %v, want [CmdB]", got)
		}
	})

	// ValidatedElementsTest.ts:430-446: "Z, CmdA" reads as "X, CmdA" and is not fatal.
	t.Run("reads a misplaced obsolete term in an otherwise list as it reads a disallowed one", func(t *testing.T) {
		t.Parallel()
		resultFor := func(flag string) (bool, error) {
			def := veCluster(t, map[string]veElement{"CmdA": {id: cmdA, conformance: "O"}, "CmdB": {id: cmdB, conformance: flag + ", CmdA"}}, nil)
			inst, err := specserver.NewElements(def, specserver.Selection{Commands: []datatype.CommandID{cmdA, cmdB}})
			if err != nil {
				return false, err
			}
			return inst.Accepts(cmdB), nil
		}
		z, zErr := resultFor("Z")
		x, xErr := resultFor("X")
		if z != x || (zErr == nil) != (xErr == nil) {
			t.Errorf("Z: %v %v, X: %v %v", z, zErr, x, xErr)
		}
		if zErr != nil {
			t.Errorf("Z fatal: %v", zErr)
		}
	})

	// ValidatedElementsTest.ts:448-464: AttrB "AttrA" beside a mandatory AttrA.
	t.Run("handles attributes with element references", func(t *testing.T) {
		t.Parallel()
		def := veCluster(t, nil, map[string]veElement{"AttrA": {id: 1, conformance: "M"}, "AttrB": {id: 2, conformance: "AttrA"}})
		inst, err := specserver.NewElements(def, specserver.Selection{Attributes: []datatype.AttributeID{2}})
		if err != nil || !inst.Serves(1) || !inst.Serves(2) {
			t.Fatalf("attributes not both served (err %v)", err)
		}
	})

	// "unimplemented mandatory commands" (ValidatedElementsTest.ts:502-593): CmdA M, CmdB FT
	// (supported), CmdC OT, CmdD "CmdA".
	mandatory := func(t *testing.T) *spec.Cluster {
		t.Helper()
		return veCluster(t, map[string]veElement{
			"CmdA": {id: cmdA, conformance: "M"}, "CmdB": {id: cmdB, conformance: "FT"},
			"CmdC": {id: cmdC, conformance: "OT"}, "CmdD": {id: cmdD, conformance: "CmdA"},
		}, nil)
	}
	ft := specserver.Selection{Features: 1 << 0, Commands: []datatype.CommandID{cmdD}}

	// ValidatedElementsTest.ts:528-544: a server that leaves its mandatory commands without a
	// handler is refused naming each, not the first alone — Go's strict
	// form is a server without Config.Unimplemented. matter.js
	// requires CmdD once CmdA is implemented; a Go element whose
	// conformance names another is optional when declared.
	t.Run("is fatal for each mandatory command that throws unimplemented in strict mode", func(t *testing.T) {
		t.Parallel()
		_, err := specserver.New(mandatory(t), ft, specserver.Config{})
		if !errors.Is(err, specserver.ErrMissingHandler) {
			t.Fatalf("err = %v, want ErrMissingHandler", err)
		}
		for _, name := range []string{"CmdA", "CmdB"} {
			if !strings.Contains(err.Error(), "command "+name+" ") {
				t.Errorf("%q does not name %s", err, name)
			}
		}
		if strings.Contains(err.Error(), "CmdC") {
			t.Errorf("%q names CmdC, whose feature is off", err)
		}
	})

	// ValidatedElementsTest.ts:557-566: matter.js takes away CmdD, required by
	// the implemented CmdA; here CmdB, required by the supported feature FT.
	t.Run("is fatal for a conditionally required command without implementation", func(t *testing.T) {
		t.Parallel()
		_, err := specserver.New(mandatory(t), ft, specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{cmdA: noop}})
		if !errors.Is(err, specserver.ErrMissingHandler) || !strings.Contains(err.Error(), "CmdB") {
			t.Fatalf("err = %v, want ErrMissingHandler naming CmdB", err)
		}
	})

	// ValidatedElementsTest.ts:580-582: the default Groups, ScenesManagement and GroupKeyManagement
	// servers — here their definitions — are accepted as they stand.
	t.Run("accepts the default ${server.name} in strict mode", func(t *testing.T) {
		t.Parallel()
		for _, def := range []*spec.Cluster{groupsdef.Definition(versiontest.Profile()), scenesdef.Definition(versiontest.Profile()), gkmdef.Definition(versiontest.Profile())} {
			if _, err := specserver.NewElements(def, specserver.Selection{}); err != nil {
				t.Errorf("%s: %v", def.Name, err)
			}
		}
	})

	// ValidatedElementsTest.ts:585-592.
	t.Run("accepts a cluster that implements its mandatory commands in strict mode", func(t *testing.T) {
		t.Parallel()
		srv, err := specserver.New(mandatory(t), ft, specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{cmdA: noop, cmdB: noop, cmdD: noop}})
		if err != nil {
			t.Fatal(err)
		}
		if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{cmdA, cmdB, cmdD}) {
			t.Errorf("AcceptedCommandList %v", got)
		}
	})

	// "element IDs" (ValidatedElementsTest.ts:595-669).
	t.Run("refuses illegal attribute, command and event IDs together", func(t *testing.T) { // ValidatedElementsTest.ts:596-611
		t.Parallel()
		def := veCluster(t, map[string]veElement{"IllegalCommand": {id: 0xFFF1_0100, conformance: "O"}},
			map[string]veElement{"IllegalAttribute": {id: 0xFFF1_5000, conformance: "O"}})
		def.Events = []spec.Event{{ID: 0xFFF1_0100, Name: "IllegalEvent", Priority: spec.PriorityInfo, Conformance: op(schema.ConfOptional)}}
		_, err := specserver.NewElements(def, specserver.Selection{})
		if !errors.Is(err, spec.ErrIllegalID) {
			t.Fatalf("err = %v, want ErrIllegalID", err)
		}
		for _, want := range []string{
			"TestCluster.IllegalAttribute: spec: illegal element id: invalid attribute ID 0xfff15000",
			"TestCluster.IllegalCommand: spec: illegal element id: invalid command ID 0xfff10100",
			"TestCluster.IllegalEvent: spec: illegal element id: invalid event ID 0xfff10100",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q lacks %q", err, want)
			}
		}
	})
	t.Run("refuses an illegal cluster ID", func(t *testing.T) { // ValidatedElementsTest.ts:613-621
		t.Parallel()
		_, err := specserver.NewElements(&spec.Cluster{ID: 0xFFF1_0001, Name: "IllegalMei", Revision: 1}, specserver.Selection{})
		if !errors.Is(err, spec.ErrIllegalID) || !strings.Contains(err.Error(), "IllegalMei.cluster") || !strings.Contains(err.Error(), "invalid cluster ID 0xfff10001") {
			t.Fatalf("err = %v", err)
		}
	})
}
