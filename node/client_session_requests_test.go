// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"math/big"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	acdef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	gcdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// The requests a controller sends on the session the device opened are
// served by the bridge's own server, as matter.js serves every session of a
// node with one (packages/node/src/node/server/InteractionServer.ts:240-268
// at 2fc8945be).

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
	return encodeRequest(t, func(e *tlv.Encoder) { req.MarshalTLV(e, versiontest.IM(), wire.AttributeValueWriter) })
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

// TestInvokeOnAClientSessionReportsItsChange: what a command changes without
// its server's notice, the fail-safe's Breadcrumb, reaches a subscription.
func TestInvokeOnAClientSessionReportsItsChange(t *testing.T) {
	site, p, _ := controllerOnClientSession(t)
	var breadcrumb atomic.Uint64
	if _, err := fabrictest.Subscribe(parityCtx(t), p, interaction.SubscribeRequest{
		Attributes:         []im.ConcreteAttributePath{{Cluster: gcdef.ClusterID, Attribute: gcdef.AttrBreadcrumb, HasEndpoint: true, HasCluster: true, HasAttribute: true}},
		MinIntervalFloor:   interaction.Interval(0),
		MaxIntervalCeiling: interaction.Interval(time.Hour),
		Updated: func(_ context.Context, r *interaction.Report) error {
			if v, ok := r.Value(0, gcdef.ClusterID, gcdef.AttrBreadcrumb); ok {
				breadcrumb.Store(v.El.Uint)
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fabrictest.Invoke(parityCtx(t), p, 0, gcdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 7}); err != nil {
		t.Fatal(err)
	}
	// Well before the subscription's next keep-alive.
	for range 20 {
		if breadcrumb.Load() == 7 {
			return
		}
		if err := site.Step(parityCtx(t), time.Second); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatalf("Breadcrumb %d reported within 20 s, want 7", breadcrumb.Load())
}

// TestAttestationOnAClientSession: the device signs its attestation over the
// challenge of the session the request came on, the one it opened.
func TestAttestationOnAClientSession(t *testing.T) {
	_, p, _ := controllerOnClientSession(t)
	octets := func(cmd datatype.CommandID, tag uint32, fields tlvFields) []byte {
		t.Helper()
		res, err := invokeOC(t, p, cmd, fields)
		if err != nil {
			t.Fatal(err)
		}
		el, _ := field(res.Fields, tag)
		if len(el.Octets) == 0 {
			t.Fatalf("command %#x answered %+v", cmd, res)
		}
		return el.Octets
	}
	dac, err := x509.ParseCertificate(octets(opcreds.CmdCertificateChainRequest, 0, func(e *tlv.Encoder) { e.PutUint(tlv.ContextTag(0), 1) }))
	if err != nil {
		t.Fatal(err)
	}
	key, ok := dac.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("DAC key %T", dac.PublicKey)
	}
	res, err := invokeOC(t, p, opcreds.CmdAttestationRequest, tlvFields(func(e *tlv.Encoder) { e.PutOctets(tlv.ContextTag(0), bytes.Repeat([]byte{7}, 32)) }))
	if err != nil {
		t.Fatal(err)
	}
	elements, _ := field(res.Fields, 0)
	sig, _ := field(res.Fields, 1)
	if len(sig.Octets) != 64 {
		t.Fatalf("AttestationResponse %+v", res)
	}
	session := fabrictestseam.PairOf(p).Peer().NewestSession()
	digest := sha256.Sum256(append(bytes.Clone(elements.Octets), session.AttestationChallenge()...))
	if !ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(sig.Octets[:32]), new(big.Int).SetBytes(sig.Octets[32:])) {
		t.Fatal("the signature is not over the challenge of the session the request came on")
	}
}

// TestTimedInteractionOnAClientSession: a command that comes after its timed
// window is answered TIMEOUT, one inside it runs, and a second TimedRequest
// inside a running window is refused.
func TestTimedInteractionOnAClientSession(t *testing.T) {
	site, p, _ := controllerOnClientSession(t)
	pr := fabrictestseam.PairOf(p).Peer()
	timed := encodeRequest(t, func(e *tlv.Encoder) { im.TimedRequest{TimeoutMs: 500}.MarshalTLV(e, versiontest.IM()) })
	arm := encodeRequest(t, func(e *tlv.Encoder) {
		im.MarshalInvokeRequestTLV(e, versiontest.IM(), im.InvokeRequest{TimedRequest: true, Invokes: []im.CommandInvocation{{
			Path:   im.ConcreteCommandPath{Cluster: gcdef.ClusterID, Command: gcdef.CmdArmFailSafe},
			Fields: gcdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 3},
		}}}, wire.CommandFieldsWriter)
	})
	status := func(msg *exchange.Message) contract.Status {
		t.Helper()
		sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(msg.Payload))
		if msg.Opcode != im.OpcodeStatusResponse || err != nil {
			t.Errorf("opcode %#x, %v; want a StatusResponse", msg.Opcode, err)
			return contract.StatusFailure
		}
		return sr.Status
	}
	converse(t, site, pr, func(ctx context.Context, c conversation) {
		if s := status(c.say(ctx, im.OpcodeTimedRequest, timed)); s != contract.StatusSuccess {
			t.Errorf("TimedRequest: %s", s)
		}
		if msg := c.say(ctx, im.OpcodeInvokeRequest, arm); msg.Opcode != im.OpcodeInvokeResponse {
			t.Errorf("the command inside its window: opcode %#x", msg.Opcode)
		}
	})
	converse(t, site, pr, func(ctx context.Context, c conversation) {
		status(c.say(ctx, im.OpcodeTimedRequest, timed))
		late := site.Clock().NewTimer(2 * time.Second)
		<-late.C()
		if s := status(c.say(ctx, im.OpcodeInvokeRequest, arm)); s != contract.StatusTimeout {
			t.Errorf("the command after its window: %s, want TIMEOUT", s)
		}
	})
	converse(t, site, pr, func(ctx context.Context, c conversation) {
		status(c.say(ctx, im.OpcodeTimedRequest, timed))
		if s := status(c.say(ctx, im.OpcodeTimedRequest, timed)); s != contract.StatusInvalidAction {
			t.Errorf("a TimedRequest inside a window: %s, want INVALID_ACTION", s)
		}
	})
}
