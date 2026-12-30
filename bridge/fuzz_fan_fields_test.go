// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"encoding/hex"
	"encoding/json"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// requestFieldID is the field id of name in the request of cmd, read from
// the generated definition def.
func requestFieldID(tb testing.TB, def *spec.Cluster, cmd datatype.CommandID, name string) uint8 {
	tb.Helper()
	fields := def.Command(cmd, spec.Request).Fields
	if i := slices.IndexFunc(fields, func(f spec.Field) bool { return f.Name == name }); i >= 0 {
		return uint8(fields[i].ID)
	}
	tb.Fatalf("%s command 0x%02X has no request field %s", def.Name, cmd, name)
	return 0
}

// FuzzFanStepFieldsReader feeds arbitrary command fields to the FanControl
// Step decoder, which a controller reaches with any payload: it must not
// panic, and it must not accept a payload without the mandatory
// Direction field. Seeded with the payloads matter.js encoded.
func FuzzFanStepFieldsReader(f *testing.F) {
	var fixtures []applicationWireFixture
	if err := json.Unmarshal(applicationWireFixturesJSON, &fixtures); err != nil {
		f.Fatal(err)
	}
	for _, fx := range fixtures {
		if fx.Kind == "commands" && fx.Element == "Step" {
			b, err := hex.DecodeString(fx.BytesHex)
			if err != nil {
				f.Fatal(err)
			}
			f.Add(b)
		}
	}
	path := im.WildcardCommandPath{Cluster: fandef.ClusterID, Command: fandef.CmdStep}
	f.Fuzz(func(t *testing.T, payload []byte) {
		dec := tlv.NewDecoder(payload)
		open, err := dec.Next()
		if err != nil || !open.IsContainer || open.Type != tlv.TypeStructure {
			return
		}
		if _, err := commandFieldsReader(spec.DefinitionsOf(versiontest.Profile()))(path, dec, open); err != nil {
			return
		}
		generic := tlv.NewDecoder(payload)
		_, _ = generic.Next()
		fields, err := wire.DecodeGenericTagMap(generic)
		if err != nil {
			return // the generic salvage is stricter about nesting; nothing to compare
		}
		if _, ok := fields[requestFieldID(t, fandef.Definition(versiontest.Profile()), fandef.CmdStep, "Direction")]; !ok {
			t.Fatalf("Step accepted without Direction: %x", payload)
		}
	})
}
