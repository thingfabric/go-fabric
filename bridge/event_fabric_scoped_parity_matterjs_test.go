// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// hostFabricEvent is the payload of an event of a host's own cluster that
// belongs to a fabric.
type hostFabricEvent struct{ fabric datatype.FabricIndex }

func (e hostFabricEvent) EventFabric() datatype.FabricIndex { return e.fabric }

// EncodeTLV implements the payload's wire form: the FabricIndex alone.
func (e hostFabricEvent) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(254), uint64(e.fabric))
	_ = enc.EndContainer()
}

// hostPlainEvent is the payload of an event of the same cluster that states no
// fabric.
type hostPlainEvent struct{}

// EncodeTLV implements the payload's wire form: an empty structure.
func (hostPlainEvent) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	_ = enc.EndContainer()
}

// TestFabricFilteredEventsParity: the request's FabricFiltered flag reaches the
// events of a Read, of a Subscribe's priming report and of the reports after
// it: a record that states another fabric than the reader's, 0 included, is left
// out when the request is filtered, and only then; one that states none goes to
// every reader (packages/protocol/src/action/server/EventReadResponse.ts:353-364
// at 2fc8945be). The reader is a session without a fabric and, for the reports
// after, one of fabric 2 too.
func TestFabricFilteredEventsParity(t *testing.T) {
	t.Parallel()
	const hostCluster datatype.ClusterID = 0xFFF1FC77
	paths := []im.ConcreteEventPath{{Endpoint: 0, Cluster: hostCluster, HasEndpoint: true, HasCluster: true}}
	attrs := []im.ConcreteAttributePath{onTimePath()}
	for _, filtered := range []bool{true, false} {
		want := 3
		if filtered {
			want = 2 // the one that states fabric 0 and the one that states none
		}
		rig := func(t *testing.T) (*Bridge, *imPeer) {
			t.Helper()
			b, nw := newStartedBridgeNet(t)
			mustAttachRoot(t, b, []contract.ClusterServer{
				&storeServer{id: 0x0006, vals: map[datatype.AttributeID]any{0x4001: uint16(0)}},
				&storeServer{id: uint32(hostCluster), vals: map[datatype.AttributeID]any{}},
			})
			b.EmitEvent(context.Background(), 0, hostCluster, 1, hostFabricEvent{2}, contract.EventPriorityInfo)
			b.EmitEvent(context.Background(), 0, hostCluster, 1, hostFabricEvent{0}, contract.EventPriorityInfo)
			b.EmitEvent(context.Background(), 0, hostCluster, 1, hostPlainEvent{}, contract.EventPriorityInfo)
			return b, newIMPeer(t, b, nw)
		}
		report := func(t *testing.T, p *imPeer) int {
			t.Helper()
			proto, body, ok := p.next(2 * time.Second)
			if !ok || proto.Opcode != im.OpcodeReportData {
				t.Fatalf("filtered %v: reply %+v (ok %t), want a ReportData", filtered, proto, ok)
			}
			rd, err := im.UnmarshalReportDataTLV(tlv.NewDecoder(body), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			return len(rd.EventReports)
		}
		t.Run("Read", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				_, p := rig(t)
				p.send(0x4111, im.OpcodeReadRequest, tlvBytes(t, versiontest.At(im.ReadRequest{EventRequests: paths, FabricFiltered: filtered}.MarshalTLV)))
				if got := report(t, p); got != want {
					t.Errorf("filtered %v: %d events, want %d", filtered, got, want)
				}
			})
		})
		t.Run("Subscribe", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, p := rig(t)
				b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
				proto := headerBytes(message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 0x4112, Initiator: true})
				datagram := secureTestDatagram(t, b, proto, tlvBytes(t, versiontest.At(im.SubscribeRequest{
					AttributeRequests: attrs, EventRequests: paths, FabricFiltered: filtered, MaxIntervalCeiling: 60,
				}.MarshalTLV)))
				// The request is answered once the report is acknowledged, which
				// this peer never does.
				done := make(chan error, 1)
				go func() { done <- b.dispatch(context.Background(), datagram, routeOf(p.conn.LocalAddr())) }()
				if got := report(t, p); got != want {
					t.Errorf("filtered %v: %d events in the priming report, want %d", filtered, got, want)
				}
				<-done
			})
		})
		t.Run("the reports after", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, _ := rig(t)
				records := b.eventLog.Query(0, hostCluster, 1, 0)
				events := make([]im.EventReport, 0, len(records))
				for _, rec := range records {
					events = append(events, rec.Report())
				}
				for _, fabric := range []datatype.FabricIndex{0, 2} { // each states one record's fabric
					target := subTarget{subject: contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: fabric, FabricFiltered: filtered}}
					got := b.authorizedEventReports(context.Background(), b.Dispatcher(), target, events)
					if len(got) != want {
						t.Errorf("filtered %v, fabric %d: %d of %d events, want %d", filtered, fabric, len(got), len(events), want)
					}
					for _, ev := range got {
						if e, states := ev.Data.Value.(contract.FabricEvent); filtered && states && e.EventFabric() != fabric {
							t.Errorf("fabric %d is told the event of fabric %d", fabric, e.EventFabric())
						}
					}
				}
			})
		})
	}
}
