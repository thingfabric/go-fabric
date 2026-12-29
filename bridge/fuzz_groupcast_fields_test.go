// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"encoding/hex"
	"encoding/json"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/internal/versiontest"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// FuzzGroupcastFieldsReader feeds arbitrary command fields to the Groupcast
// decoders, which a controller reaches with any payload it likes: they must
// neither panic nor accept a payload without its mandatory fields. Seeded
// with the payloads matter.js encoded.
func FuzzGroupcastFieldsReader(f *testing.F) {
	var fixtures []groupcastWireFixture
	if err := json.Unmarshal(groupcastWireFixturesJSON, &fixtures); err != nil {
		f.Fatal(err)
	}
	commands := map[string]uint8{"JoinGroup": 0, "LeaveGroup": 1, "UpdateGroupKey": 3, "ConfigureAuxiliaryAcl": 4, "GroupcastTesting": 5}
	for _, fx := range fixtures {
		if cmd, ok := commands[fx.Element]; ok && fx.Kind == "commands" {
			b, err := hex.DecodeString(fx.BytesHex)
			if err != nil {
				f.Fatal(err)
			}
			f.Add(cmd, b)
		}
	}
	f.Fuzz(func(t *testing.T, cmd uint8, payload []byte) {
		dec := tlv.NewDecoder(payload)
		open, err := dec.Next()
		if err != nil || !open.IsContainer || open.Type != tlv.TypeStructure {
			return
		}
		fields, err := commandFieldsReader(spec.DefinitionsOf(versiontest.Profile()))(im.WildcardCommandPath{Cluster: mattercore.GroupcastClusterID, Command: datatype.CommandID(cmd % 6)}, dec, open)
		if err != nil {
			return
		}
		if req, ok := fields.(groupcastdef.JoinGroupRequest); ok && req.Endpoints == nil {
			t.Fatalf("JoinGroup accepted without Endpoints: %x", payload)
		}
	})
}
