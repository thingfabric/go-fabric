// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	acdef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/tlv"
)

// The requests a controller sends on the session the device opened are
// served by the bridge's own server, as matter.js serves every session of a
// node with one (packages/node/src/node/server/InteractionServer.ts:240-268
// at effbe2151). Each case shows what the client stack's server did not do.

// TestReadOnAClientSessionReportsEvents: an event read is answered from the
// node's event log.
func TestReadOnAClientSessionReportsEvents(t *testing.T) {
	_, p, _ := controllerOnClientSession(t)
	events, err := fabrictest.Events(parityCtx(t), p, im.ConcreteEventPath{Cluster: basicinfo.ClusterID, Event: basicinfo.EventStartUp, HasEndpoint: true, HasCluster: true, HasEvent: true})
	if err != nil || len(events) == 0 {
		t.Fatalf("StartUp events %+v, %v; want the device's", events, err)
	}
	if n := len(p.Device.Node().Sessions().Sessions()); n != 0 {
		t.Fatalf("the read arrived on the server stack (%d sessions)", n)
	}
}

// conversation is one exchange of the controller on the session the device
// opened, message by message.
type conversation struct {
	t *testing.T
	x *exchange.Exchange
}

// say sends one message and returns the device's answer; run on the site.
func (c conversation) say(ctx context.Context, opcode uint8, payload []byte) *exchange.Message {
	c.t.Helper()
	if err := c.x.Send(ctx, opcode, payload, exchange.SendOptions{}); err != nil {
		c.t.Errorf("send opcode %#x: %v", opcode, err)
		return &exchange.Message{}
	}
	msg, err := c.x.Next(ctx, exchange.ReceiveOptions{})
	if err != nil {
		c.t.Errorf("the answer to opcode %#x: %v", opcode, err)
		return &exchange.Message{}
	}
	return msg
}

// converse runs talk on a new exchange of the one session p has, the
// device's own.
func converse(t *testing.T, site *fabrictest.Site, pr *peer.Peer, talk func(ctx context.Context, c conversation)) {
	t.Helper()
	if err := site.Run(parityCtx(t), func(ctx context.Context) error {
		x, err := pr.Exchanges().Initiate(pr.NewestSession(), im.InteractionModelProtocolID, exchange.Options{})
		if err != nil {
			return err
		}
		defer x.Close()
		talk(ctx, conversation{t, x})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func encodeRequest(t *testing.T, marshal func(*tlv.Encoder)) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	marshal(enc)
	body, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// aclChunk is one chunk of an ACL write: a REPLACE by replace, or an ADD of
// add.
func aclChunk(t *testing.T, more bool, replace spec.List[acdef.AccessControlEntryStruct], add *acdef.AccessControlEntryStruct) []byte {
	t.Helper()
	path := im.ConcreteAttributePath{Cluster: acdef.ClusterID, Attribute: acdef.AttrAcl, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	req := im.WriteRequest{MoreChunkedMessages: more}
	if add != nil {
		path.HasListIndex, path.ListAppend = true, true
		req.Writes = []im.AttributeWrite{{Path: path, Value: im.AttributeValue{Value: *add}}}
	} else {
		req.Writes = []im.AttributeWrite{{Path: path, Value: im.AttributeValue{Value: replace}}}
	}
	return encodeRequest(t, func(e *tlv.Encoder) { req.MarshalTLV(e, wire.AttributeValueWriter) })
}

func entryFor(privilege acdef.AccessControlEntryPrivilegeEnum, subject uint64) acdef.AccessControlEntryStruct {
	return acdef.AccessControlEntryStruct{Privilege: privilege, AuthMode: acdef.AccessControlEntryAuthModeCase, Subjects: spec.ValueOf([]uint64{subject}), Targets: spec.NullOf[[]acdef.AccessControlTargetStruct]()}
}

func writeStatus(t *testing.T, msg *exchange.Message) contract.Status {
	t.Helper()
	resp, err := im.UnmarshalWriteResponseTLV(tlv.NewDecoder(msg.Payload))
	if msg.Opcode != im.OpcodeWriteResponse || err != nil || len(resp.Responses) != 1 {
		t.Errorf("opcode %#x, %+v, %v; want a WriteResponse of one status", msg.Opcode, resp, err)
		return contract.StatusFailure
	}
	return resp.Responses[0].Status.Status
}

// TestChunkedWriteOnAClientSession: an ACL replaced in two chunks holds
// both entries after.
func TestChunkedWriteOnAClientSession(t *testing.T) {
	site, p, ctlAddr := controllerOnClientSession(t)
	admin := entryFor(acdef.AccessControlEntryPrivilegeAdminister, uint64(ctlAddr.NodeID))
	viewer := entryFor(acdef.AccessControlEntryPrivilegeView, 0x77)
	converse(t, site, fabrictestseam.PairOf(p).Peer(), func(ctx context.Context, c conversation) {
		if s := writeStatus(t, c.say(ctx, im.OpcodeWriteRequest, aclChunk(t, true, spec.List[acdef.AccessControlEntryStruct]{admin}, nil))); s != contract.StatusSuccess {
			t.Errorf("the REPLACE: %s", s)
		}
		if s := writeStatus(t, c.say(ctx, im.OpcodeWriteRequest, aclChunk(t, false, nil, &viewer))); s != contract.StatusSuccess {
			t.Errorf("the ADD: %s", s)
		}
	})
	entries, err := p.Device.Node().Store().ListACL(parityCtx(t), ctlAddr.FabricIndex)
	if err != nil || len(entries) != 2 {
		t.Fatalf("ACL %+v, %v; want the two entries of the chunked write", entries, err)
	}
}
