// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

// A port of matter.js packages/protocol/test/interaction/InteractionClientMessengerTest.ts
// at 2fc8945be: the client messenger's read, subscribe and write
// exchanges, driven through Interaction against a scripted peer. The
// trimming of DataVersionFilters is held by TestEncodeFitting, the chunking of
// a write TestInteractionClientMessengerWriteChunking. The
// "abandonSubscription" group (InteractionClientMessengerTest.ts:361-539) has
// no messenger-level counterpart; what an abandoned subscribe answers is held
// by TestClientInteractionSubscribeAbandonedReportParity.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// icmTopTags returns the context tags of a message's top-level fields.
func icmTopTags(t *testing.T, payload []byte) []uint32 {
	t.Helper()
	dec := tlv.NewDecoder(payload)
	if _, err := dec.Next(); err != nil {
		t.Fatal(err)
	}
	var tags []uint32
	for {
		el, err := dec.Next()
		if err != nil {
			t.Fatal(err)
		}
		if el.IsEndContainer {
			return tags
		}
		tags = append(tags, el.Tag.Number)
		if el.IsContainer {
			if _, err := spec.ReadContainer(dec, el); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func icmReadAsync(c *interaction.Interaction, paths ...im.ConcreteAttributePath) <-chan error {
	ch := make(chan error, 1)
	go func() {
		_, err := c.Read(context.Background(), interaction.ReadRequest{Attributes: paths})
		ch <- err
	}()
	return ch
}

// TestInteractionClientMessengerRead ports "reads attributes" and "throws
// a received error when the peer answers a read with a StatusResponse
// ${status}" (InteractionClientMessengerTest.ts:99-167). The 0x7777
// variant has no Go form: a status is a uint8 (contract.Status).
func TestInteractionClientMessengerRead(t *testing.T) {
	t.Parallel()

	t.Run("reads attributes", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		done := icmReadAsync(c, im.ConcreteAttributePath{})
		req := s.next(t)
		if req.proto.Opcode != im.OpcodeReadRequest || len(req.payload) >= exchange.MaxPayloadSize {
			t.Fatalf("opcode 0x%02X, %d bytes", req.proto.Opcode, len(req.payload))
		}
		// {interactionModelRevision, isFabricFiltered: true, attributeRequests: [{}]}:
		// AttributeRequests (0), IsFabricFiltered (3), the revision (0xFF).
		if tags := icmTopTags(t, req.payload); !slices.Equal(tags, []uint32{0, 3, 0xFF}) {
			t.Fatalf("ReadRequest fields %v", tags)
		}
		rr, err := im.UnmarshalReadRequestTLV(tlv.NewDecoder(req.payload))
		if err != nil || !rr.FabricFiltered || len(rr.AttributeRequests) != 1 || rr.AttributeRequests[0] != (im.ConcreteAttributePath{}) {
			t.Fatalf("ReadRequest %+v (%v)", rr, err)
		}
		s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeReportData, reportChunk(t, false, true))
		if err := await(t, done); err != nil {
			t.Fatal(err)
		}
	})

	for _, status := range []contract.Status{contract.StatusUnsupportedAccess, contract.StatusSuccess} {
		t.Run(fmt.Sprintf("throws a received error when the peer answers a read with a StatusResponse %d", status), func(t *testing.T) {
			t.Parallel()
			s := newScripted(t)
			c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
			done := icmReadAsync(c, im.ConcreteAttributePath{})
			s.reply(t, s.next(t), im.InteractionModelProtocolID, im.OpcodeStatusResponse, statusResponse(t, status))
			var se *interaction.StatusError
			if err := await(t, done); !errors.As(err, &se) || se.Status != status {
				t.Fatalf("read answered with %v: %v, want a *StatusError with it", status, err)
			}
		})
	}
}

// TestInteractionClientMessengerSubscribe ports "subscribes attributes"
// (InteractionClientMessengerTest.ts:205-245): the request, the priming
// report answered with Success, the subscribe response finalising it.
func TestInteractionClientMessengerSubscribe(t *testing.T) {
	t.Parallel()
	t.Run("subscribes attributes", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg})
		// One DataVersionFilter, which fits (InteractionClientMessengerTest.ts:236
		// at 2fc8945be).
		filter := im.DataVersionFilter{Endpoint: 1, Cluster: 0, DataVersion: 1}
		done := subscribeAsync(c, interaction.SubscribeRequest{
			Attributes:         []im.ConcreteAttributePath{{}},
			DataVersionFilters: []im.DataVersionFilter{filter},
			MinIntervalFloor:   interaction.Interval(0), MaxIntervalCeiling: interaction.Interval(time.Second),
		})
		req := s.next(t)
		if req.proto.Opcode != im.OpcodeSubscribeRequest || len(req.payload) >= exchange.MaxPayloadSize {
			t.Fatalf("opcode 0x%02X, %d bytes", req.proto.Opcode, len(req.payload))
		}
		// KeepSubscriptions (0), the floor (1), the ceiling (2),
		// AttributeRequests (3), IsFabricFiltered (7), DataVersionFilters
		// (8), the revision.
		if tags := icmTopTags(t, req.payload); !slices.Equal(tags, []uint32{0, 1, 2, 3, 7, 8, 0xFF}) {
			t.Fatalf("SubscribeRequest fields %v", tags)
		}
		sr, err := im.UnmarshalSubscribeRequestTLV(tlv.NewDecoder(req.payload))
		if err != nil || !sr.KeepSubscriptions || sr.MinIntervalFloor != 0 || sr.MaxIntervalCeiling != 1 || !sr.FabricFiltered ||
			len(sr.AttributeRequests) != 1 || sr.AttributeRequests[0] != (im.ConcreteAttributePath{}) ||
			len(sr.DataVersionFilters) != 1 || sr.DataVersionFilters[0] != filter {
			t.Fatalf("SubscribeRequest %+v (%v)", sr, err)
		}
		priming := encode(t, func(e *tlv.Encoder) {
			im.ReportData{HasSubscription: true, SubscriptionID: 1}.MarshalTLV(e, versiontest.IM(), func(*tlv.Encoder, tlv.Tag, im.AttributeValue) error { return nil })
		})
		s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeReportData, priming)
		status := s.next(t)
		if status.proto.Opcode != im.OpcodeStatusResponse || decodeStatus(t, status.payload) != contract.StatusSuccess {
			t.Fatalf("priming report answered with opcode 0x%02X", status.proto.Opcode)
		}
		s.reply(t, status, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, 1, 10))
		res := await(t, done)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.sub.ID() != 1 || res.sub.MaxInterval() != 10*time.Second {
			t.Fatalf("subscription %d, %v", res.sub.ID(), res.sub.MaxInterval())
		}
		// allDataVersionFiltersSent (InteractionClientMessengerTest.ts:239-240 at
		// 2fc8945be): every filter was sent, so the wildcard subscription
		// primes compactly — an unacknowledged final report status closes it
		// (PeerSubscription.ts:104).
		interaction.ReportInterrupted(res.sub, "final-unacknowledged")
		select {
		case <-res.sub.Done():
		default:
			t.Fatal("all DataVersionFilters sent, but the subscription was not counted as priming compactly")
		}
	})
	t.Run("subscribes attributes with too many dataVersionFilters", func(t *testing.T) {
		t.Parallel()
		// The shortening itself is held by
		// TestEncodeFitting;
		// this case holds allDataVersionFiltersSent false
		// (InteractionClientMessengerTest.ts:288-289 at 2fc8945be) through the compact-priming estimate.
		s := newScripted(t)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg})
		filters := manyFilters(200)
		sub := subscribed(t, s, c, interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{{}}, DataVersionFilters: filters}, 1)
		interaction.ReportInterrupted(sub, "final-unacknowledged")
		select {
		case <-sub.Done():
			t.Fatal("DataVersionFilters dropped, but the subscription was counted as priming compactly")
		default:
		}
		sub.Close()
	})
}

// icmEntry is ENTRY of InteractionClientMessengerTest.ts:542, 300 bytes.
var icmEntry = bytes.Repeat([]byte{0xab}, 300)

func icmOctets(b []byte) spec.Node {
	return spec.Node{El: tlv.Element{Type: tlv.TypeOctetStr2, Octets: b}}
}

func icmOctetList(n int) spec.Node {
	l := spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}}
	for range n {
		l.Children = append(l.Children, icmOctets(icmEntry))
	}
	return l
}

// icmWrite is attributeData of InteractionClientMessengerTest.ts:544-553:
// endpoint 1, cluster 0x1234.
func icmWrite(attribute datatype.AttributeID, value spec.Node) interaction.WriteRequest {
	return interaction.WriteRequest{Path: attrPath(1, 0x1234, attribute), Value: interaction.Raw(value)}
}

// icmRefused checks that a write is refused with nothing sent.
func icmRefused(t *testing.T, s *scripted, done <-chan writeResult) {
	t.Helper()
	if res := await(t, done); !errors.Is(res.err, interaction.ErrRequestTooLarge) {
		t.Fatalf("write: %v, want ErrRequestTooLarge", res.err)
	}
	if n := len(s.conn.ch); n != 0 {
		t.Fatalf("%d messages sent, want none", n)
	}
}

// TestInteractionClientMessengerWrites ports the "writes" group
// (InteractionClientMessengerTest.ts:541-958) for a write that fits one
// message and the writes refused before anything is sent; the chunking
// cases are TestInteractionClientMessengerWriteChunking
// (write_chunk_parity_matterjs_test.go).
func TestInteractionClientMessengerWrites(t *testing.T) {
	t.Parallel()

	t.Run("sends a write that fits one message unchanged, with MoreChunkedMessages encoded as false", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		done := writeAsync(c, []interaction.WriteRequest{icmWrite(1, icmOctets(icmEntry)), icmWrite(2, icmOctets(icmEntry))}, interaction.WriteOptions{})
		req := s.next(t)
		// TimedRequest false (1), WriteRequests (2), MoreChunkedMessages
		// false (3), the revision; no SuppressResponse.
		if tags := icmTopTags(t, req.payload); !slices.Equal(tags, []uint32{1, 2, 3, 0xFF}) {
			t.Fatalf("WriteRequest fields %v", tags)
		}
		wr, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(req.payload), nodeReader)
		if err != nil || wr.TimedRequest || wr.SuppressResponse || wr.MoreChunkedMessages || len(wr.Writes) != 2 {
			t.Fatalf("WriteRequest %+v (%v)", wr, err)
		}
		for i, w := range wr.Writes {
			if w.Path != attrPath(1, 0x1234, datatype.AttributeID(i+1)) || w.HasDataVersion || !bytes.Equal(w.Value.Value.(spec.Node).El.Octets, icmEntry) {
				t.Fatalf("write %d: %+v", i, w.Path)
			}
		}
		s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t,
			im.AttributeStatus{Path: attrPath(1, 0x1234, 1)}, im.AttributeStatus{Path: attrPath(1, 0x1234, 2)}))
		if res := await(t, done); res.err != nil || len(res.res) != 2 {
			t.Fatalf("statuses %+v (%v)", res.res, res.err)
		}
	})

	t.Run("leaves false flags out of the encoded write when forced", func(t *testing.T) {
		t.Parallel()
		// InteractionClientMessengerTest.ts:602-610 at 2fc8945be (matter.js #5069):
		// with omitFalseFlags the WriteRequest carries neither flag.
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		done := writeAsync(c, []interaction.WriteRequest{icmWrite(1, icmOctets(icmEntry))}, interaction.WriteOptions{OmitFalseFlags: true})
		req := s.next(t)
		if tags := icmTopTags(t, req.payload); !slices.Equal(tags, []uint32{2, 3, 0xFF}) {
			t.Fatalf("WriteRequest fields %v, want WriteRequests, MoreChunkedMessages and the revision", tags)
		}
		s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t, im.AttributeStatus{Path: attrPath(1, 0x1234, 1)}))
		if res := await(t, done); res.err != nil {
			t.Fatal(res.err)
		}
	})

	t.Run("refuses a timed write whose statuses would not fit one WriteResponse", func(t *testing.T) {
		t.Parallel()
		// smallValuesFitting (InteractionClientMessengerTest.ts:647-655 at
		// 2fc8945be): booleans until the WriteRequest is full; their worst
		// statuses do not fit one WriteResponse.
		small := func(n int) []im.AttributeWrite {
			out := make([]im.AttributeWrite, 0, n)
			for i := range n {
				out = append(out, im.AttributeWrite{Path: attrPath(1, 0x1234, datatype.AttributeID(i)), Value: im.AttributeValue{Value: true}})
			}
			return out
		}
		size := func(f func(*tlv.Encoder)) int { return len(encode(t, f)) }
		requestSize := func(n int) int {
			return size(func(e *tlv.Encoder) {
				im.WriteRequest{Writes: small(n)}.MarshalTLV(e, versiontest.IM(), func(e *tlv.Encoder, tag tlv.Tag, v im.AttributeValue) error { e.PutBool(tag, true); return nil })
			})
		}
		count := 1
		for requestSize(count+1) <= exchange.MaxPayloadSize {
			count++
		}
		worst := im.WriteResponse{}
		for _, w := range small(count) {
			worst.Responses = append(worst.Responses, im.AttributeStatus{Path: w.Path, Status: im.StatusIB{Status: contract.StatusFailure, ClusterStatus: 1, HasClusterStatus: true}})
		}
		if size(versiontest.At(worst.MarshalTLV)) <= exchange.MaxPayloadSize {
			t.Fatalf("the worst WriteResponse of %d writes fits one message", count)
		}
		writes := make([]interaction.WriteRequest, 0, count)
		for i := range count {
			writes = append(writes, interaction.WriteRequest{Path: attrPath(1, 0x1234, datatype.AttributeID(i)), Value: interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeBoolTrue, Bool: true}})})
		}
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		icmRefused(t, s, writeAsync(c, writes, interaction.WriteOptions{Timed: true}))
	})

	for _, flag := range []string{"timedRequest", "suppressResponse"} {
		t.Run("refuses to chunk a write with "+flag, func(t *testing.T) {
			t.Parallel()
			s := newScripted(t)
			c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
			writes := make([]interaction.WriteRequest, 0, 10)
			for i := range 10 {
				writes = append(writes, icmWrite(datatype.AttributeID(i), icmOctets(icmEntry)))
			}
			opts := interaction.WriteOptions{Timed: flag == "timedRequest", SuppressResponse: flag == "suppressResponse"}
			icmRefused(t, s, writeAsync(c, writes, opts))
		})
	}

	t.Run("refuses a whole list at a wildcard path that does not fit one message", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		w := icmWrite(1, icmOctetList(8))
		w.Path.HasEndpoint = false
		// The messenger's whole-list IB: Write chunks no list here.
		icmRefused(t, s, writeAsync(c, []interaction.WriteRequest{w}, interaction.WriteOptions{DisableListChunking: true}))
	})

	t.Run("refuses a single value that does not fit one message", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		large := icmWrite(1, icmOctets(bytes.Repeat([]byte{0xab}, 1300)))
		icmRefused(t, s, writeAsync(c, []interaction.WriteRequest{large}, interaction.WriteOptions{}))
	})

	t.Run("sends a timed versioned list write that fits one message unchanged", func(t *testing.T) {
		t.Parallel()
		// versionedList(2) (InteractionClientMessengerTest.ts:766-774 at
		// 2fc8945be): a REPLACE with the empty list and two
		// ADDs, every IB at DataVersion 7; Go builds it from the list value.
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		w := icmWrite(1, icmOctetList(2))
		version := datatype.DataVersion(7)
		w.DataVersion = &version
		done := writeAsync(c, []interaction.WriteRequest{w}, interaction.WriteOptions{Timed: true})
		timed := s.next(t)
		if timed.proto.Opcode != im.OpcodeTimedRequest {
			t.Fatalf("opcode 0x%02X, want TimedRequest", timed.proto.Opcode)
		}
		s.reply(t, timed, im.InteractionModelProtocolID, im.OpcodeStatusResponse, statusResponse(t, contract.StatusSuccess))
		req := s.next(t)
		wr, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(req.payload), nodeReader)
		if err != nil || !wr.TimedRequest || wr.MoreChunkedMessages || len(wr.Writes) != 3 {
			t.Fatalf("WriteRequest %+v (%v)", wr, err)
		}
		for i, a := range wr.Writes {
			n := a.Value.Value.(spec.Node)
			if !a.HasDataVersion || a.DataVersion != 7 || a.Path.Endpoint != 1 || a.Path.Cluster != 0x1234 || a.Path.Attribute != 1 {
				t.Fatalf("IB %d: %+v", i, a)
			}
			switch {
			case i == 0 && (a.Path.HasListIndex || n.El.Type != tlv.TypeArray || len(n.Children) != 0):
				t.Fatalf("REPLACE %+v", a.Path)
			case i > 0 && (!a.Path.ListAppend || !bytes.Equal(n.El.Octets, icmEntry)):
				t.Fatalf("ADD %d %+v", i, a.Path)
			}
		}
		s.reply(t, req, im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t))
		if res := await(t, done); res.err != nil {
			t.Fatal(res.err)
		}
	})
}
