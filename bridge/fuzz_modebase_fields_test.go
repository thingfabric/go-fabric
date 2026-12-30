// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"encoding/hex"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// FuzzChangeToModeFieldsReader feeds arbitrary command fields to the
// ModeBase ChangeToMode decoder, which a controller reaches with any
// payload: it must not panic, and it must not accept a payload without
// the mandatory NewMode. Seeded with the payloads matter.js encoded.
func FuzzChangeToModeFieldsReader(f *testing.F) {
	for _, fx := range loadApplianceFixturesForFuzz(f) {
		if fx.Kind == "commands" && fx.Element == "ChangeToMode" {
			b, err := hex.DecodeString(fx.BytesHex)
			if err != nil {
				f.Fatal(err)
			}
			f.Add(b)
		}
	}
	path := im.WildcardCommandPath{Cluster: rvcrunmode.ClusterID, Command: rvcrunmode.CmdChangeToMode}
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
		if _, ok := fields[requestFieldID(t, rvcrunmode.Definition(versiontest.Profile()), rvcrunmode.CmdChangeToMode, "NewMode")]; !ok {
			t.Fatalf("ChangeToMode accepted without NewMode: %x", payload)
		}
	})
}
