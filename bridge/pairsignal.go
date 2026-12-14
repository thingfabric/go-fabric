// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"net"
	"sync/atomic"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/transport/btp"
)

// pairSignals is the node's pairing recorder's sink
// (internal/pairsignal), set through internal/bridgeseam; nil records
// nothing.
type pairSignals struct {
	sink atomic.Pointer[pairsignal.Sink]
}

// pairSignal hands e to the recorder, stamped with the bridge's clock.
func (b *Bridge) pairSignal(e pairsignal.Event) {
	p := b.gate.signals.sink.Load()
	if p == nil {
		return
	}
	if e.At.IsZero() {
		e.At = b.clk().Now()
	}
	(*p)(e)
}

// pairSignalsOn reports whether a recorder listens, so a producer skips
// building an event nobody reads.
func (b *Bridge) pairSignalsOn() bool { return b.gate.signals.sink.Load() != nil }

// transportOf is "ble" for a BTP route, else "ip".
func transportOf(src net.Addr) string {
	if _, ok := src.(btp.Addr); ok {
		return "ble"
	}
	return "ip"
}

// commissioningCluster reports the root clusters whose commands the
// pairing report records: GeneralCommissioning, NetworkCommissioning,
// AdministratorCommissioning and OperationalCredentials.
func commissioningCluster(c datatype.ClusterID) bool {
	switch c {
	case generalcommissioning.ClusterID, networkcommissioning.ClusterID, admdef.ClusterID, opcredsdef.ClusterID:
		return true
	}
	return false
}

// observeCommissioningInvoke hands the recorder every answered command of
// the root's commissioning clusters in req: the request's fields and the
// response, from which the recorder keeps the scalars it records.
func (b *Bridge) observeCommissioningInvoke(subject contract.Subject, req im.InvokeRequest, resp im.InvokeResponse) {
	if !b.pairSignalsOn() {
		return
	}
	for i := range resp.Responses {
		ent := &resp.Responses[i]
		if ent.Path.Endpoint != 0 || !commissioningCluster(ent.Path.Cluster) {
			continue
		}
		e := pairsignal.Event{
			Kind: pairsignal.Command, Cluster: uint32(ent.Path.Cluster), Command: uint32(ent.Path.Command),
			PASE: subject.IsPASE(), FabricIndex: uint8(subject.Fabric),
		}
		for j := range req.Invokes {
			inv := &req.Invokes[j]
			if inv.Path != nil && inv.Path.ClusterID() == ent.Path.Cluster && inv.Path.CommandID() == ent.Path.Command &&
				(!ent.HasCommandRef || !inv.HasCommandRef || inv.CommandRef == ent.CommandRef) {
				e.Fields = inv.Fields
				break
			}
		}
		if ent.IsStatus {
			e.Status = uint8(ent.Status.Status)
			if ent.Status.HasClusterStatus {
				c := ent.Status.ClusterStatus
				e.ClusterCode = &c
			}
		} else if ent.HasResponse {
			e.Response = ent.Response
		}
		b.pairSignal(e)
	}
}

// btpObserver is the bridge as a [btp.Observer].
type btpObserver struct{ b *Bridge }

// ObserveBTP implements btp.Observer.
func (o btpObserver) ObserveBTP(e btp.Event) { o.b.observeBTP(e) }

// observeBTP hands the recorder a BLE connection event at header level.
func (b *Bridge) observeBTP(e btp.Event) {
	b.pairSignal(pairsignal.Event{
		At: e.At, Kind: pairsignal.BTP, Stage: string(e.Kind), Cause: string(e.Reason), Peer: e.Peer, Transport: "ble",
		Versions: e.Versions, MTU: int(e.RequestMTU), LinkMTU: e.LinkMTU, Window: e.Window, SegmentSize: e.SegmentSize,
	})
}
