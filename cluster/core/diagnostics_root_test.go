// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	ethdiagdef "thingfabric.dev/go-fabric/cluster/spec/ethernetnetworkdiagnostics"
	swdiagdef "thingfabric.dev/go-fabric/cluster/spec/softwarediagnostics"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
)

type heap struct {
	free, used, mark uint64
	known            bool
	resets           int
	resetErr         error
}

func (h *heap) CurrentHeapFree(context.Context) (uint64, bool)          { return h.free, h.known }
func (h *heap) CurrentHeapUsed(context.Context) (uint64, bool)          { return h.used, h.known }
func (h *heap) CurrentHeapHighWatermark(context.Context) (uint64, bool) { return h.mark, h.known }
func (h *heap) ResetWatermarks(context.Context) error {
	h.resets++
	return h.resetErr
}

// TestParityMatterJS_SoftwareDiagnostics: the generated server (matter.js
// SoftwareDiagnosticsServer.ts:14) serving the host's heap values, 0 where
// the host cannot tell (chip SoftwareDiagnosticsCluster.cpp:98-109), and
// WTRMRK with ResetWatermarks only when the host provides watermarks
// (SoftwareDiagnosticsCluster.h:87-95).
func TestParityMatterJS_SoftwareDiagnostics(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	bare, err := NewSoftwareDiagnostics(SoftwareDiagnosticsConfig{})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, bare, swdiagdef.Definition, 0)
	if len(bare.MatterDescribe().Attributes) != 0 || len(bare.MatterDescribe().AcceptedCommands) != 0 {
		t.Errorf("bare server lists %v / %v", bare.MatterDescribe().Attributes, bare.MatterDescribe().AcceptedCommands)
	}

	h := &heap{free: 100, used: 200, mark: 300, known: true}
	srv, err := NewSoftwareDiagnostics(SoftwareDiagnosticsConfig{Heap: h, Watermarks: h})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, swdiagdef.Definition, uint32(swdiagdef.FeatureWatermarks))
	for id, want := range map[datatype.AttributeID]uint64{
		swdiagdef.AttrCurrentHeapFree: 100, swdiagdef.AttrCurrentHeapUsed: 200, swdiagdef.AttrCurrentHeapHighWatermark: 300,
	} {
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != want {
			t.Errorf("attribute 0x%04X = %v (%v), want %d", id, v, ok, want)
		}
	}
	h.known = false
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), swdiagdef.AttrCurrentHeapUsed); v != uint64(0) {
		t.Errorf("unknown heap reads %v, want 0", v)
	}
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), swdiagdef.AttrThreadMetrics); ok {
		t.Error("ThreadMetrics served")
	}
	if !slices.Equal(srv.MatterDescribe().AcceptedCommands, []datatype.CommandID{swdiagdef.CmdResetWatermarks}) {
		t.Errorf("accepted %v", srv.MatterDescribe().AcceptedCommands)
	}
	if _, err := srv.MatterInvoke(ctx, swdiagdef.CmdResetWatermarks, nil); err != nil || h.resets != 1 {
		t.Errorf("ResetWatermarks: %v, %d resets", err, h.resets)
	}
	h.resetErr = errors.New("no")
	if _, err := srv.MatterInvoke(ctx, swdiagdef.CmdResetWatermarks, nil); err == nil {
		t.Error("ResetWatermarks error not answered")
	}
	if _, err := bare.MatterInvoke(ctx, swdiagdef.CmdResetWatermarks, nil); statusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("ResetWatermarks without WTRMRK: %v", err)
	}
}

type ether struct{ known bool }

func (e ether) PHYRate(context.Context) (ethdiagdef.PHYRateEnum, bool) {
	return ethdiagdef.PHYRateRate1G, e.known
}
func (e ether) FullDuplex(context.Context) (duplex, ok bool)     { return true, e.known }
func (e ether) CarrierDetect(context.Context) (carrier, ok bool) { return true, e.known }
func (e ether) TimeSinceReset(context.Context) (uint64, bool)    { return 42, e.known }

// TestParityMatterJS_EthernetNetworkDiagnostics: the generated server
// (matter.js EthernetNetworkDiagnosticsServer.ts:14) without PKTCNT /
// ERRCNT, serving the host's values; null for PHYRate, FullDuplex and
// CarrierDetect and 0 for TimeSinceReset where the host cannot tell (chip
// EthernetDiagnosticsCluster.cpp:69-121).
func TestParityMatterJS_EthernetNetworkDiagnostics(t *testing.T) {
	t.Parallel()
	optional := []datatype.AttributeID{ethdiagdef.AttrPhyRate, ethdiagdef.AttrFullDuplex, ethdiagdef.AttrCarrierDetect, ethdiagdef.AttrTimeSinceReset}
	srv, err := NewEthernetNetworkDiagnostics(EthernetNetworkDiagnosticsConfig{Reporter: ether{known: true}, Attributes: optional})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, ethdiagdef.Definition, 0)
	if len(srv.MatterDescribe().AcceptedCommands) != 0 {
		t.Errorf("accepted %v", srv.MatterDescribe().AcceptedCommands)
	}
	for id, want := range map[datatype.AttributeID]any{
		ethdiagdef.AttrPhyRate: uint8(ethdiagdef.PHYRateRate1G), ethdiagdef.AttrFullDuplex: true,
		ethdiagdef.AttrCarrierDetect: true, ethdiagdef.AttrTimeSinceReset: uint64(42),
	} {
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != want {
			t.Errorf("attribute 0x%04X = %v (%v), want %v", id, v, ok, want)
		}
	}
	unknown, err := NewEthernetNetworkDiagnostics(EthernetNetworkDiagnosticsConfig{Reporter: ether{}, Attributes: optional})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[datatype.AttributeID]any{
		ethdiagdef.AttrPhyRate: nil, ethdiagdef.AttrFullDuplex: nil, ethdiagdef.AttrCarrierDetect: nil, ethdiagdef.AttrTimeSinceReset: uint64(0),
	} {
		if v, ok := unknown.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != want {
			t.Errorf("unknown attribute 0x%04X = %v (%v), want %v", id, v, ok, want)
		}
	}
	if _, ok := unknown.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ethdiagdef.AttrPacketRxCount); ok {
		t.Error("PacketRxCount served without PKTCNT")
	}
	if _, err := NewEthernetNetworkDiagnostics(EthernetNetworkDiagnosticsConfig{}); !errors.Is(err, ErrNilReporter) {
		t.Errorf("no reporter: %v", err)
	}
	if _, err := NewEthernetNetworkDiagnostics(EthernetNetworkDiagnosticsConfig{Reporter: ether{}, Attributes: []datatype.AttributeID{ethdiagdef.AttrPacketRxCount}}); err == nil {
		t.Error("PacketRxCount accepted without PKTCNT")
	}
}
