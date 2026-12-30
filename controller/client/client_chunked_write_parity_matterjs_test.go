// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// labels is labels of ClientChunkedWriteTest.ts:20-25; a label takes some 40
// bytes on the wire, and 50 of them do not fit one UDP message.
func labels(count int) []userlabeldef.LabelStruct {
	out := make([]userlabeldef.LabelStruct, count)
	for i := range out {
		out[i] = userlabeldef.LabelStruct{Label: fmt.Sprintf("label%011d", i), Value: fmt.Sprintf("value%011d", i)}
	}
	return out
}

// chunkedPair is withPair (ClientChunkedWriteTest.ts:31-59): a light with a
// UserLabel, and a network that drops — and records — a datagram larger than
// one UDP message, which a real network or peer would drop.
func chunkedPair(t *testing.T) (cp *clientPair, oversized func() []int) {
	t.Helper()
	cp = newClientPair(t, clientPairOptions{lightDecls: []device.Declaration{userlabeldef.Declare{}}})
	var mu sync.Mutex
	var dropped []int
	cp.site.Net().Filter(func(d fabrictest.Datagram) bool {
		if len(d.Payload) > exchange.MaxPayloadSize+64 {
			mu.Lock()
			dropped = append(dropped, len(d.Payload))
			mu.Unlock()
			return false
		}
		return true
	})
	return cp, func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(dropped)
	}
}

// writeLabels is writeLabels (ClientChunkedWriteTest.ts:61-73): the LabelList
// written, with the version of the image's UserLabel cluster version(current)
// when version is set; it returns the statuses and the device's LabelList.
func writeLabels(t *testing.T, value []userlabeldef.LabelStruct, opts client.WriteOptions, version func(uint32) uint32) (interaction.WriteStatuses, []userlabeldef.LabelStruct) {
	t.Helper()
	cp, oversized := chunkedPair(t)
	w := client.WriteRequest{Path: cp.lightPath(userlabeldef.ClusterID, userlabeldef.AttrLabelList), Value: spec.List[userlabeldef.LabelStruct](value)}
	if version != nil {
		v, ok := cp.node.Endpoint(cp.lightEP).Cluster(userlabeldef.ClusterID).Version()
		if !ok {
			t.Fatal("no version of UserLabel in the image")
		}
		v = datatype.DataVersion(version(uint32(v)))
		w.DataVersion = &v
	}
	var statuses interaction.WriteStatuses
	cp.run(t, func(ctx context.Context) (err error) {
		statuses, err = cp.node.Write(ctx, []client.WriteRequest{w}, opts)
		return err
	})
	if o := oversized(); len(o) != 0 {
		t.Fatalf("oversized datagrams %v", o)
	}
	return statuses, cp.light.UserLabel().Get(context.Background()).LabelList
}

func expectWritten(t *testing.T, statuses interaction.WriteStatuses, got, want []userlabeldef.LabelStruct) {
	t.Helper()
	if len(statuses) == 0 {
		t.Fatal("no statuses")
	}
	for _, s := range statuses {
		if s.Status != contract.StatusSuccess {
			t.Fatalf("status %v", s.Status)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("LabelList %d entries, want %d", len(got), len(want))
	}
}

// TestClientChunkedWriteParity ports matter.js's ClientChunkedWriteTest
// (packages/node/test/node/ClientChunkedWriteTest.ts at 2fc8945be) on
// fabrictest: the write chunking of sendWriteCommand
// (InteractionMessenger.ts:1344-1551) against the module's device.
func TestClientChunkedWriteParity(t *testing.T) {
	t.Parallel()

	t.Run("writes a list larger than one message as an empty REPLACE and ADDs across chunks", func(t *testing.T) {
		t.Parallel()
		statuses, got := writeLabels(t, labels(50), client.WriteOptions{}, nil)
		expectWritten(t, statuses, got, labels(50))
	})

	t.Run("writes a whole list larger than one message as an empty REPLACE and ADDs across chunks", func(t *testing.T) {
		t.Parallel()
		statuses, got := writeLabels(t, labels(50), client.WriteOptions{DisableListChunking: true}, nil)
		expectWritten(t, statuses, got, labels(50))
	})

	t.Run("writes a list with a matching data version that fits one message", func(t *testing.T) {
		t.Parallel()
		statuses, got := writeLabels(t, labels(3), client.WriteOptions{}, func(v uint32) uint32 { return v })
		expectWritten(t, statuses, got, labels(3))
	})

	t.Run("writes a list with a matching data version across chunks", func(t *testing.T) {
		t.Parallel()
		statuses, got := writeLabels(t, labels(50), client.WriteOptions{}, func(v uint32) uint32 { return v })
		expectWritten(t, statuses, got, labels(50))
	})

	t.Run("rejects every entry of a list write with a stale data version", func(t *testing.T) {
		t.Parallel()
		statuses, got := writeLabels(t, labels(3), client.WriteOptions{}, func(v uint32) uint32 { return v - 1 })
		if len(statuses) != 4 {
			t.Fatalf("%d statuses, want 4", len(statuses))
		}
		for _, s := range statuses {
			if s.Status != contract.StatusDataVersionMismatch {
				t.Fatalf("status %v, want DataVersionMismatch", s.Status)
			}
		}
		if len(got) != 0 {
			t.Fatalf("LabelList %v, want empty", got)
		}
	})

	// "ends a chunked list write whose REPLACE failed, so the next write of the
	// list is not busy" (ClientChunkedWriteTest.ts:134-148 at 2fc8945be): the
	// ADDs of a chunked list write whose REPLACE failed are not sent, the
	// write ends with an empty last message, and the next write of the list
	// is not answered BUSY.
	t.Run("ends a chunked list write whose REPLACE failed, so the next write of the list is not busy", func(t *testing.T) {
		t.Parallel()
		cp, oversized := chunkedPair(t)
		path := cp.lightPath(userlabeldef.ClusterID, userlabeldef.AttrLabelList)
		v, ok := cp.node.Endpoint(cp.lightEP).Cluster(userlabeldef.ClusterID).Version()
		if !ok {
			t.Fatal("no version of UserLabel in the image")
		}
		stale := v - 1
		var failed, next interaction.WriteStatuses
		cp.run(t, func(ctx context.Context) (err error) {
			failed, err = cp.node.Write(ctx, []client.WriteRequest{{Path: path, Value: spec.List[userlabeldef.LabelStruct](labels(50)), DataVersion: &stale}}, client.WriteOptions{})
			if err != nil {
				return err
			}
			next, err = cp.node.Write(ctx, []client.WriteRequest{{Path: path, Value: spec.List[userlabeldef.LabelStruct](labels(2))}}, client.WriteOptions{})
			return err
		})
		if o := oversized(); len(o) != 0 {
			t.Fatalf("oversized datagrams %v", o)
		}
		if len(failed) != 51 {
			t.Fatalf("%d statuses of the stale write, want 51", len(failed))
		}
		for i, s := range failed {
			// The ADDs were never sent: their statuses are the client's own.
			if s.Status != contract.StatusDataVersionMismatch || s.Received != (i == 0) {
				t.Fatalf("status %d: %+v; want DataVersionMismatch, received %v", i, s, i == 0)
			}
		}
		if len(next) != 3 {
			t.Fatalf("%d statuses of the next write, want 3", len(next))
		}
		for _, s := range next {
			if s.Status != contract.StatusSuccess {
				t.Fatalf("next write: status %v, want SUCCESS", s.Status)
			}
		}
		if got := cp.light.UserLabel().Get(context.Background()).LabelList; !slices.Equal(got, labels(2)) {
			t.Fatalf("LabelList %d entries, want 2", len(got))
		}
	})

	t.Run("writes small values whose statuses do not fit one WriteResponse although the request does", func(t *testing.T) {
		t.Parallel()
		cp, oversized := chunkedPair(t)
		nodeLabel := im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x28, Attribute: 5, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		requestSize := func(count int) int {
			req := im.WriteRequest{}
			for range count {
				req.Writes = append(req.Writes, im.AttributeWrite{Path: nodeLabel, Value: im.AttributeValue{Value: spec.String("")}})
			}
			e := tlv.NewEncoder()
			req.MarshalTLV(e, versiontest.IM(), func(e *tlv.Encoder, tag tlv.Tag, v im.AttributeValue) error {
				v.Value.(spec.Encodable).EncodeTLV(e, tag)
				return nil
			})
			b, _ := e.Bytes()
			return len(b)
		}
		count := 1
		for requestSize(count+1) <= exchange.MaxPayloadSize {
			count++
		}
		writes := make([]client.WriteRequest, count)
		for i := range writes {
			writes[i] = client.WriteRequest{Path: nodeLabel, Value: spec.String("")}
		}
		var statuses interaction.WriteStatuses
		cp.run(t, func(ctx context.Context) (err error) {
			statuses, err = cp.node.Write(ctx, writes, client.WriteOptions{})
			return err
		})
		if o := oversized(); len(o) != 0 {
			t.Fatalf("oversized datagrams %v", o)
		}
		if len(statuses) != count {
			t.Fatalf("%d statuses, want %d", len(statuses), count)
		}
		for _, s := range statuses {
			if s.Status != contract.StatusSuccess {
				t.Fatalf("status %v", s.Status)
			}
		}
	})
}

// TestClientWriteRefusedBeforeSending: a write the controller refuses
// before it sends is matched through the facade's own errors — a timed
// list write larger than one message is ErrRequestTooLarge, a negative
// TimedTimeout on a timed write ErrMalformedRequest — and the device's
// list is unchanged (issue 544).
func TestClientWriteRefusedBeforeSending(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value []userlabeldef.LabelStruct
		opts  client.WriteOptions
		want  error
	}{
		"timed, larger than one message": {labels(50), client.WriteOptions{Timed: true}, client.ErrRequestTooLarge},
		"timed, negative timed timeout":  {labels(1), client.WriteOptions{Timed: true, TimedTimeout: -time.Second}, client.ErrMalformedRequest},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cp, _ := chunkedPair(t)
			w := client.WriteRequest{Path: cp.lightPath(userlabeldef.ClusterID, userlabeldef.AttrLabelList), Value: spec.List[userlabeldef.LabelStruct](tc.value)}
			var err error
			cp.run(t, func(ctx context.Context) error {
				_, err = cp.node.Write(ctx, []client.WriteRequest{w}, tc.opts)
				return nil
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := cp.light.UserLabel().Get(context.Background()).LabelList; len(got) != 0 {
				t.Fatalf("LabelList has %d entries after a refused write", len(got))
			}
		})
	}
}
