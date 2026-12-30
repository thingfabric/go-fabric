// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/route"
)

type writeResult struct {
	res interaction.WriteStatuses
	err error
}

func writeAsync(c *interaction.Interaction, writes []interaction.WriteRequest, opts interaction.WriteOptions) <-chan writeResult {
	ch := make(chan writeResult, 1)
	go func() {
		res, err := c.Write(context.Background(), writes, opts)
		ch <- writeResult{res, err}
	}()
	return ch
}

// nodeReader keeps a written value as a node tree.
func nodeReader(_ im.ConcreteAttributePath, el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
	if el.IsContainer {
		n, err := spec.ReadContainer(dec, el)
		return im.AttributeValue{Value: n}, err
	}
	return im.AttributeValue{Value: spec.Node{El: el}}, nil
}

func attrPath(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, attribute datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: endpoint, Cluster: cluster, Attribute: attribute, HasEndpoint: true, HasCluster: true, HasAttribute: true}
}

// list is a node tree of an array of unsigned integers.
func list(values ...uint64) spec.Node {
	n := spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}}
	for _, v := range values {
		n.Children = append(n.Children, spec.Node{El: tlv.Element{Type: tlv.TypeUnsignedInt1, Uint: v}})
	}
	return n
}

func writeResponse(t *testing.T, statuses ...im.AttributeStatus) []byte {
	t.Helper()
	return encode(t, func(e *tlv.Encoder) { im.WriteResponse{Responses: statuses}.MarshalTLV(e, versiontest.IM()) })
}

// TestWrite: the WriteRequest's shape (TlvWriteRequest: not timed, the
// DataVersion, MoreChunkedMessages false), the statuses of the
// WriteResponse with their cluster status, and WriteStatuses.Err
// (WriteResult.ts:40-60).
func TestWrite(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
	version := datatype.DataVersion(9)
	label := attrPath(0, 0x0028, 0x0005)
	done := writeAsync(c, []interaction.WriteRequest{
		{Path: label, Value: interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeUTF8Str1, String: "x"}}), DataVersion: &version},
		{Path: attrPath(1, 0x0006, 0x4003), Value: interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeUnsignedInt1, Uint: 1}})},
	}, interaction.WriteOptions{})
	req := s.next(t)
	if req.proto.Opcode != im.OpcodeWriteRequest {
		t.Fatalf("opcode 0x%02X", req.proto.Opcode)
	}
	wr, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(req.payload), nodeReader)
	if err != nil || wr.TimedRequest || wr.SuppressResponse || wr.MoreChunkedMessages || len(wr.Writes) != 2 {
		t.Fatalf("WriteRequest %+v (%v)", wr, err)
	}
	if w := wr.Writes[0]; !w.HasDataVersion || w.DataVersion != 9 || w.Value.Value.(spec.Node).El.String != "x" || w.Path.Attribute != 5 {
		t.Fatalf("first write %+v", w)
	}
	failed := attrPath(1, 0x0006, 0x4003)
	s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t,
		im.AttributeStatus{Path: label, Status: im.StatusIB{Status: contract.StatusSuccess}},
		im.AttributeStatus{Path: failed, Status: im.StatusIB{Status: contract.StatusConstraintError, ClusterStatus: 4, HasClusterStatus: true}},
	))
	r := await(t, done)
	if r.err != nil || len(r.res) != 2 || r.res[1].Status != contract.StatusConstraintError || *r.res[1].ClusterStatus != 4 {
		t.Fatalf("result %+v, %v", r.res, r.err)
	}
	var se *interaction.StatusError
	if err := r.res.Err(); !errors.As(err, &se) || se.Status != contract.StatusConstraintError || se.Path == nil || se.Path.Attribute != 0x4003 {
		t.Fatalf("Err() = %v", err)
	}
	if err := r.res[:1].Err(); err != nil {
		t.Fatalf("Err() of a success = %v", err)
	}
	both := interaction.WriteStatuses{r.res[1], r.res[1]}
	if err := both.Err(); err == nil || errors.As(err, &se) && se.Status != contract.StatusConstraintError {
		t.Fatalf("joined Err() = %v", err)
	}
	// An empty WriteResponse is an empty result (ClientInteraction.ts:455-457).
	done = writeAsync(c, []interaction.WriteRequest{{Path: label, Value: interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeUTF8Str1, String: "y"}})}}, interaction.WriteOptions{})
	s.reply(t, s.next(t), im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t))
	if r := await(t, done); r.err != nil || r.res == nil || len(r.res) != 0 {
		t.Fatalf("empty response %+v, %v", r.res, r.err)
	}
}

// TestWriteChunksLists: a list is written as REPLACE-ALL with the empty
// list and one append (ListIndex null) per element (Write.ts:169-191,
// TlvArray.ts:163-171), timed when asked with a timeout (Write.ts:90);
// AccessControl ACL is not chunked (:176), nor anything with chunking
// off.
func TestWriteChunksLists(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
	binding := attrPath(1, 0x001E, 0x0000)
	done := writeAsync(c, []interaction.WriteRequest{{Path: binding, Value: interaction.Raw(list(1, 2))}}, interaction.WriteOptions{TimedTimeout: 3 * time.Second})
	timed := s.next(t)
	tr, err := im.UnmarshalTimedRequestTLV(tlv.NewDecoder(timed.payload))
	if timed.proto.Opcode != im.OpcodeTimedRequest || err != nil || tr.TimeoutMs != 3000 {
		t.Fatalf("TimedRequest %+v (%v)", tr, err)
	}
	s.reply(t, timed, im.InteractionModelProtocolID, im.OpcodeStatusResponse, statusResponse(t, contract.StatusSuccess))
	req := s.next(t)
	wr, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(req.payload), nodeReader)
	if err != nil || !wr.TimedRequest || len(wr.Writes) != 3 {
		t.Fatalf("chunked WriteRequest %+v (%v)", wr, err)
	}
	first := wr.Writes[0]
	if first.Path.HasListIndex || first.Value.Value.(spec.Node).El.Type != tlv.TypeArray || len(first.Value.Value.(spec.Node).Children) != 0 {
		t.Fatalf("REPLACE-ALL %+v", first)
	}
	for i, w := range wr.Writes[1:] {
		if !w.Path.ListAppend || w.Value.Value.(spec.Node).El.Uint != uint64(i+1) {
			t.Fatalf("append %d: %+v", i, w)
		}
	}
	s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t))
	await(t, done)

	for name, tc := range map[string]struct {
		path im.ConcreteAttributePath
		opts interaction.WriteOptions
	}{
		"acl":          {attrPath(0, 0x001F, 0x0000), interaction.WriteOptions{}},
		"extension":    {attrPath(0, 0x001F, 0x0001), interaction.WriteOptions{}},
		"chunking off": {binding, interaction.WriteOptions{DisableListChunking: true}},
	} {
		done := writeAsync(c, []interaction.WriteRequest{{Path: tc.path, Value: interaction.Raw(list(1, 2))}}, tc.opts)
		req := s.next(t)
		wr, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(req.payload), nodeReader)
		if err != nil || len(wr.Writes) != 1 || len(wr.Writes[0].Value.Value.(spec.Node).Children) != 2 {
			t.Fatalf("%s: %+v (%v)", name, wr, err)
		}
		s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t))
		await(t, done)
	}
}

// TestWriteSuppressed: a suppressed write expects an ack only; a stray
// response other than an error StatusResponse is tolerated, an error
// StatusResponse is a *StatusError (InteractionMessenger.ts:1567-1591).
func TestWriteSuppressed(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
	value := interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeBoolTrue, Bool: true}})
	writes := []interaction.WriteRequest{{Path: attrPath(1, 0x0006, 0x0000), Value: value}}
	opts := interaction.WriteOptions{SuppressResponse: true}

	done := writeAsync(c, writes, opts)
	req := s.next(t)
	if wr, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(req.payload), nodeReader); err != nil || !wr.SuppressResponse {
		t.Fatalf("WriteRequest %+v (%v)", wr, err)
	}
	s.ack(t, req)
	if r := await(t, done); r.err != nil || r.res != nil {
		t.Fatalf("acknowledged: %+v, %v", r.res, r.err)
	}
	done = writeAsync(c, writes, opts)
	s.reply(t, s.next(t), im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t))
	if r := await(t, done); r.err != nil {
		t.Fatalf("stray WriteResponse: %v", r.err)
	}
	done = writeAsync(c, writes, opts)
	s.reply(t, s.next(t), im.InteractionModelProtocolID, im.OpcodeStatusResponse, statusResponse(t, contract.StatusUnsupportedAccess))
	var se *interaction.StatusError
	if r := await(t, done); !errors.As(r.err, &se) || se.Status != contract.StatusUnsupportedAccess {
		t.Fatalf("error StatusResponse: %v", r.err)
	}
}

// TestWriteMalformed: the requests Write refuses before it sends. The empty
// list, the version on a wildcard endpoint and the missing attribute are
// matter.js's refusals (`MalformedRequestError`, Write.ts:80-85,
// Write.ts:125-127, Write.ts:134-141 and Write.ts:148-151); no value, the
// zero spec.Value and a value of no element are this module's.
func TestWriteMalformed(t *testing.T) {
	t.Parallel()
	var zeroValue spec.Value[uint16]
	s := newScripted(t)
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
	v := datatype.DataVersion(1)
	value := interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeBoolTrue, Bool: true}})
	for name, writes := range map[string][]interaction.WriteRequest{
		"none":                  nil,
		"wildcard with version": {{Path: im.ConcreteAttributePath{Cluster: 6, Attribute: 0, HasCluster: true, HasAttribute: true}, Value: value, DataVersion: &v}},
		"no attribute":          {{Path: im.ConcreteAttributePath{Endpoint: 1, Cluster: 6, HasEndpoint: true, HasCluster: true}, Value: value}},
		"no value":              {{Path: attrPath(1, 6, 0)}},
		// The zero spec.Value is no value: nil, never a null.
		"zero spec.Value": {{Path: attrPath(1, 6, 0), Value: zeroValue}},
	} {
		if _, err := c.Write(context.Background(), writes, interaction.WriteOptions{}); !errors.Is(err, interaction.ErrMalformedRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A value whose EncodeTLV writes no element: refused as unencodable,
	// never sent as an AttributeDataIB without Data.
	noElement := []interaction.WriteRequest{{Path: attrPath(1, 6, 0), Value: spec.ValueOf(map[string]int{"a": 1})}}
	if _, err := c.Write(context.Background(), noElement, interaction.WriteOptions{}); !errors.Is(err, im.ErrUnencodableValue) {
		t.Errorf("a value of no element: %v, want ErrUnencodableValue", err)
	}
}

// TestRawRoundTrip: a node tree written through Raw reads back the same —
// every element type a report can carry.
func TestRawRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := func(n uint32) tlv.Tag { return tlv.ContextTag(uint8(n)) }
	in := spec.Node{El: tlv.Element{Type: tlv.TypeStructure, IsContainer: true}, Children: []spec.Node{
		{El: tlv.Element{Tag: ctx(0), Type: tlv.TypeSignedInt1, Int: -3}},
		{El: tlv.Element{Tag: ctx(1), Type: tlv.TypeUnsignedInt2, Uint: 300}},
		{El: tlv.Element{Tag: ctx(2), Type: tlv.TypeBoolFalse}},
		{El: tlv.Element{Tag: ctx(3), Type: tlv.TypeFloat4, Float: 1.5}},
		{El: tlv.Element{Tag: ctx(4), Type: tlv.TypeFloat8, Float: 2.25}},
		{El: tlv.Element{Tag: ctx(5), Type: tlv.TypeUTF8Str1, String: "s"}},
		{El: tlv.Element{Tag: ctx(6), Type: tlv.TypeOctetStr1, Octets: []byte{1, 2}}},
		{El: tlv.Element{Tag: ctx(7), Type: tlv.TypeNull, IsNull: true}},
		{El: tlv.Element{Tag: ctx(8), Type: tlv.TypeList, IsContainer: true}, Children: []spec.Node{{El: tlv.Element{Tag: ctx(1), Type: tlv.TypeUnsignedInt1, Uint: 1}}}},
	}}
	b := encode(t, func(e *tlv.Encoder) { interaction.Raw(in).EncodeTLV(e, tlv.AnonymousTag()) })
	out, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil || len(out.Children) != len(in.Children) {
		t.Fatalf("%+v (%v)", out, err)
	}
	c := out.Children
	if c[0].El.Int != -3 || c[1].El.Uint != 300 || c[2].El.Bool || c[3].El.Float != 1.5 || c[4].El.Float != 2.25 ||
		c[5].El.String != "s" || len(c[6].El.Octets) != 2 || !c[7].El.IsNull || c[8].El.Type != tlv.TypeList || c[8].Children[0].El.Uint != 1 {
		t.Fatalf("round trip %+v", c)
	}
}

// tcpChannel is a reliable channel with TCP's message size; it drops what
// is sent.
type tcpChannel struct{ closed chan struct{} }

func (c *tcpChannel) Send([]byte) error           { return nil }
func (c *tcpChannel) Transport() route.Transport  { return route.TransportTCP }
func (c *tcpChannel) Reliable() bool              { return true }
func (c *tcpChannel) MaxMessageSize() int         { return 64000 }
func (c *tcpChannel) Remote() net.Addr            { return &net.TCPAddr{IP: net.ParseIP("fd00::9"), Port: 5540} }
func (c *tcpChannel) Close(context.Context) error { return nil }
func (c *tcpChannel) Closed() <-chan struct{}     { return c.closed }

// newestTCP is a provider whose newest session is a TCP one while its
// exchanges go over the UDP session of the embedded provider — the
// transport resolution picking UDP next to a newer TCP session.
type newestTCP struct {
	interaction.Provider
	tcp *exchange.Session
}

func (p newestTCP) Session() *exchange.Session { return p.tcp }

// TestWriteChunksForTheExchangeSession: a write's chunks are sized for the
// session its exchange goes on, not for the provider's newest session: with
// a TCP session newest and the exchange on UDP, a write larger than one UDP
// message is split. Mirrors matter.js InteractionMessenger.ts:1444 (`const {
// maxPayloadSize } = this.exchange`).
func TestWriteChunksForTheExchangeSession(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	key := bytes.Repeat([]byte{0x33}, 16)
	ch := &tcpChannel{closed: make(chan struct{})}
	t.Cleanup(func() { close(ch.closed) }) // before the manager's Close, which waits for the channel
	tcp, err := s.mgr.NewSecureSession(exchange.SecureSessionConfig{
		ID: 0x0105, Route: attachRoute(t, s.mgr, ch), FabricIndex: 1,
		Channel: channel.Config{EncryptKey: key, DecryptKey: key, LocalNodeID: 0x1111, PeerNodeID: 0x2222, PeerSessionID: 0x7105},
	})
	if err != nil {
		t.Fatal(err)
	}
	if tcp.MaxPayloadSize() <= exchange.MaxPayloadSize {
		t.Fatal("the TCP session takes no larger payload")
	}
	c := interaction.Bind(newestTCP{Provider: interaction.SessionProvider(s.mgr, s.session), tcp: tcp}, interaction.Config{})
	writes := make([]interaction.WriteRequest, 0, 40)
	for i := range 40 {
		writes = append(writes, interaction.WriteRequest{
			Path:  attrPath(1, 0xFFF1FC00, datatype.AttributeID(i)),
			Value: interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeOctetStr1, Octets: bytes.Repeat([]byte{0xAB}, 64)}}),
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.Write(ctx, writes, interaction.WriteOptions{})
	}()
	first := s.next(t)
	req, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(first.payload), nodeReader)
	if err != nil {
		t.Fatal(err)
	}
	if !req.MoreChunkedMessages || len(first.payload) > exchange.MaxPayloadSize {
		t.Fatalf("first chunk %d bytes, more %v: want a UDP-sized chunk with more to come", len(first.payload), req.MoreChunkedMessages)
	}
	cancel()
	<-done
}

// TestNegativeTimedTimeoutIsRefused: a timed write or invoke with a
// negative TimedTimeout is ErrMalformedRequest before anything is sent,
// not a TimedRequest of a wrapped timeout.
func TestNegativeTimedTimeoutIsRefused(t *testing.T) {
	t.Parallel()
	s := newScripted(t)
	c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
	value := interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeBoolTrue, Bool: true}})
	for _, timeout := range []time.Duration{-time.Millisecond, -time.Second} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := c.Write(ctx, []interaction.WriteRequest{{Path: attrPath(1, 6, 0), Value: value}}, interaction.WriteOptions{Timed: true, TimedTimeout: timeout})
		if !errors.Is(err, interaction.ErrMalformedRequest) {
			t.Errorf("write with TimedTimeout %v: %v, want ErrMalformedRequest", timeout, err)
		}
		_, err = c.Invoke(ctx, 1, spec.CustomRequest{Cluster: 6, Command: 1}, interaction.InvokeOptions{Timed: true, TimedTimeout: timeout})
		if !errors.Is(err, interaction.ErrMalformedRequest) {
			t.Errorf("invoke with TimedTimeout %v: %v, want ErrMalformedRequest", timeout, err)
		}
		cancel()
	}
}
