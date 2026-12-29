// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestGeneratedResponsePayload sends a generated response payload through
// the invoke path: the response names its own command id and encodes as
// matter.js does (application-wire-fixtures.json, mode_response_stuck).
func TestGeneratedResponsePayload(t *testing.T) {
	t.Parallel()
	resp := rvcrunmode.ChangeToModeResponse{Status: rvcrunmode.ModeChangeStatusStuck, StatusText: "Stuck under the sofa"}
	ent := im.InvokeResponseEntry{
		Path:     im.ConcreteCommandPath{Cluster: rvcrunmode.ClusterID, Command: rvcrunmode.CmdChangeToMode},
		Response: resp,
	}
	wire.ResponseCommandOf(&ent)
	if ent.Path.Command != rvcrunmode.CmdChangeToModeResponse {
		t.Errorf("response command 0x%02X", ent.Path.Command)
	}
	if got := encodeCommandResponse(t, resp); got != "152400412c0114537475636b20756e6465722074686520736f666118" {
		t.Errorf("encoded %s", got)
	}
}

// TestGeneratedRequestDecoding decodes a request of a cluster the bridge
// has no hand-written decoder for through the generated definition's
// registry entry, with the status matter.js answers a rejected payload
// with. RvcRunMode's ChangeToMode has a hand-written decoder, so the test
// registers the definition under a cluster id no switch case claims.
func TestGeneratedRequestDecoding(t *testing.T) {
	t.Parallel()
	alias := *rvcrunmode.Definition(versiontest.Profile())
	alias.ID = 0xFFF5_0054
	if spec.DefinitionsOf(versiontest.Profile()).Cluster(alias.ID) == nil { // a second run (-count) keeps the first's: Register panics on a duplicate
		spec.Register(&alias)
	}
	got := decodeCommandFields(t, alias.ID, rvcrunmode.CmdChangeToMode, "1524000718")
	if got != (rvcrunmode.ChangeToModeRequest{NewMode: 7}) {
		t.Errorf("decoded %#v", got)
	}
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutUint(tlv.ContextTag(0), 300)
	_ = enc.EndContainer()
	b, _ := enc.Bytes()
	dec := tlv.NewDecoder(b)
	open, _ := dec.Next()
	if _, err := commandFieldsReader(spec.DefinitionsOf(versiontest.Profile()))(im.WildcardCommandPath{Cluster: alias.ID, Command: rvcrunmode.CmdChangeToMode}, dec, open); !isStatus(err, contract.StatusConstraintError) {
		t.Errorf("NewMode 300: %v", err)
	}
}

func isStatus(err error, status contract.Status) bool {
	var sce im.StatusCodeError
	return errors.As(err, &sce) && sce.MatterStatusCode() == status
}
