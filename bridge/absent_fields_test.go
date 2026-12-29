// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestAbsentCommandFieldsDecodeAsEmpty: an InvokeRequest whose
// CommandDataIB carries no CommandFields decodes through the bridge's
// reader exactly as one carrying an empty structure: a command with a
// mandatory field answers INVALID_COMMAND (a definition-decoded and a
// hand-read cluster), one with optional fields only gets its decoded empty
// request, and a command without fields — by definition or by hand reader —
// hands no payload on (matter.js TlvNoArguments decodes to nothing,
// packages/types/src/tlv/TlvVoid.ts:20-22 at 2fc8945be).
func TestAbsentCommandFieldsDecodeAsEmpty(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		cluster   datatype.ClusterID
		cmd       datatype.CommandID
		status    contract.Status
		nilFields bool
	}{
		{"Identify.Identify, IdentifyTime mandatory", 0x0003, 0x00, contract.StatusInvalidCommand, true},
		{"OnOff.OffWithEffect, mandatory fields", 0x0006, 0x40, contract.StatusInvalidCommand, true},
		{"GeneralCommissioning.ArmFailSafe (hand read)", 0x0030, 0x00, contract.StatusInvalidCommand, true},
		{"DoorLock.LockDoor, PINCode optional", 0x0101, 0x00, contract.StatusSuccess, false},
		{"OnOff.Off, no fields", 0x0006, 0x00, contract.StatusSuccess, true},
		{"AdministratorCommissioning.RevokeCommissioning, no fields", 0x003C, 0x02, contract.StatusSuccess, true},
		{"GeneralCommissioning.CommissioningComplete (hand read), no fields", 0x0030, 0x04, contract.StatusSuccess, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path := im.ConcreteCommandPath{Endpoint: 1, Cluster: c.cluster, Command: c.cmd}
			decode := func(fields bool) im.CommandInvocation {
				enc := tlv.NewEncoder()
				im.MarshalInvokeRequestTLV(enc, versiontest.IM(), im.InvokeRequest{Invokes: []im.CommandInvocation{{Path: path}}}, func(enc *tlv.Encoder, tag tlv.Tag, _ any) {
					if fields {
						enc.StartStruct(tag)
						_ = enc.EndContainer()
					}
				})
				wire, err := enc.Bytes()
				if err != nil {
					t.Fatal(err)
				}
				req, err := im.UnmarshalInvokeRequestTLV(tlv.NewDecoder(wire), commandFieldsReader(spec.DefinitionsOf(versiontest.Profile())))
				if err != nil || len(req.Invokes) != 1 {
					t.Fatalf("unmarshal: %v", err)
				}
				return req.Invokes[0]
			}
			absent, empty := decode(false), decode(true)
			if absent.DecodeStatus != c.status || (absent.Fields == nil) != c.nilFields {
				t.Errorf("absent: status %v, fields %#v; want %v, nil %v", absent.DecodeStatus, absent.Fields, c.status, c.nilFields)
			}
			if absent.DecodeStatus != empty.DecodeStatus || (absent.Fields == nil) != (empty.Fields == nil) {
				t.Errorf("absent %+v and empty %+v decode differently", absent, empty)
			}
		})
	}
}
