// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// newerEvent is an event payload of which the bridge's version has Kept and
// not Late.
type newerEvent struct {
	Kept uint8
	Late *uint8
}

func (v newerEvent) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint32(tlv.ContextTag(0), uint32(v.Kept))
	if v.Late != nil {
		enc.PutUint32(tlv.ContextTag(1), uint32(*v.Late))
	}
	_ = enc.EndContainer()
}

// TestEventWithAFieldTheVersionLacksIsNotRecorded: a payload that carries a
// field the bridge's Matter version does not state takes no event number and
// reaches nobody, whichever server emitted it; without the field, by value or
// pointer, it is recorded.
func TestEventWithAFieldTheVersionLacksIsNotRecorded(t *testing.T) {
	t.Parallel()
	const cluster = 0xFFF1_FC5E
	spec.Register(&spec.Cluster{ID: cluster, Name: "NewerEvent", Revision: 1, Events: []spec.Event{{
		ID: 0, Name: "Done", Conformance: schema.Conformance{Text: "M", Op: schema.ConfMandatory},
		Fields: []spec.Field{{ID: 0, Name: "Kept", Type: spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8}}},
		Decode: func(spec.Node) (any, error) { return newerEvent{}, nil },
	}}})
	inBubble(t, func(t *testing.T) {
		b, logs, _ := newLoggedBridgeW625(t, nil)
		late := uint8(1)
		for _, data := range []any{newerEvent{}, newerEvent{Late: &late}, &newerEvent{Late: &late}, &newerEvent{}} {
			b.EmitEvent(context.Background(), 1, cluster, 0, data, contract.EventPriorityInfo)
		}
		recs := b.EventLog().Query(1, cluster, 0, 0)
		if len(recs) != 2 || recs[1].Number != recs[0].Number+1 {
			t.Errorf("recorded %+v, want the two payloads without the field, on consecutive numbers", recs)
		}
		waitLogW625(t, logs, "level=ERROR msg=matter.event.foreign_field subsystem=matter.bridge endpoint=1 cluster=4294048862 event=0 version=1.6")
	})
}

// TestAnEventTheVersionLacksIsNotRecorded: an event only another Matter version
// has takes no event number and reaches nobody, whichever server emitted it;
// one of the version and a vendor's on the same cluster are recorded.
func TestAnEventTheVersionLacksIsNotRecorded(t *testing.T) {
	t.Parallel()
	const vendor = 0xFFF1_0001
	inBubble(t, func(t *testing.T) {
		b, logs, _ := newLoggedBridgeW625(t, nil)
		for _, id := range []datatype.EventID{demdef.EventPowerRangeAdjustStart, demdef.EventPaused, vendor} {
			b.EmitEvent(context.Background(), 1, demdef.ClusterID, id, nil, contract.EventPriorityInfo)
		}
		if recs := b.EventLog().Query(1, demdef.ClusterID, demdef.EventPowerRangeAdjustStart, 0); len(recs) != 0 {
			t.Errorf("recorded %+v", recs)
		}
		for _, id := range []datatype.EventID{demdef.EventPaused, vendor} {
			if recs := b.EventLog().Query(1, demdef.ClusterID, id, 0); len(recs) != 1 {
				t.Errorf("event 0x%X recorded %d times, want once", id, len(recs))
			}
		}
		waitLogW625(t, logs, "level=ERROR msg=matter.event.foreign subsystem=matter.bridge endpoint=1 cluster=152 event=4 version=1.6")
	})
}
