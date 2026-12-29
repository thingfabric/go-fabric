// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	ethdiagdef "thingfabric.dev/go-fabric/cluster/spec/ethernetnetworkdiagnostics"
	swdiagdef "thingfabric.dev/go-fabric/cluster/spec/softwarediagnostics"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
)

type heap struct {
	free, used, mark uint64
	err              error
	resets           int
	resetErr         error
}

func (h *heap) CurrentHeapFree(context.Context) (uint64, error)          { return h.free, h.err }
func (h *heap) CurrentHeapUsed(context.Context) (uint64, error)          { return h.used, h.err }
func (h *heap) CurrentHeapHighWatermark(context.Context) (uint64, error) { return h.mark, h.err }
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
	bare, err := NewSoftwareDiagnostics(SoftwareDiagnosticsConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, bare, swdiagdef.Definition(versiontest.Profile()), 0)
	if len(bare.MatterDescribe().Attributes) != 0 || len(bare.MatterDescribe().AcceptedCommands) != 0 {
		t.Errorf("bare server lists %v / %v", bare.MatterDescribe().Attributes, bare.MatterDescribe().AcceptedCommands)
	}

	h := &heap{free: 100, used: 200, mark: 300}
	srv, err := NewSoftwareDiagnostics(SoftwareDiagnosticsConfig{Version: versiontest.Profile(), Heap: h, Watermarks: h})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, swdiagdef.Definition(versiontest.Profile()), uint32(swdiagdef.FeatureWatermarks))
	for id, want := range map[datatype.AttributeID]uint64{
		swdiagdef.AttrCurrentHeapFree: 100, swdiagdef.AttrCurrentHeapUsed: 200, swdiagdef.AttrCurrentHeapHighWatermark: 300,
	} {
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != want {
			t.Errorf("attribute 0x%04X = %v (%v), want %d", id, v, ok, want)
		}
	}
	h.err = fmt.Errorf("heap: %w", errors.ErrUnsupported)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), swdiagdef.AttrCurrentHeapUsed); v != uint64(0) {
		t.Errorf("unknown heap reads %v, want 0", v)
	}
	h.err = errors.New("procfs is gone")
	for _, id := range []datatype.AttributeID{swdiagdef.AttrCurrentHeapFree, swdiagdef.AttrCurrentHeapUsed, swdiagdef.AttrCurrentHeapHighWatermark} {
		if v, ok := srv.MatterRead(ctx, id); ok {
			t.Errorf("attribute 0x%04X of a heap that failed reads %v, want a failed read", id, v)
		}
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

type ether struct{ err error }

func (e ether) PHYRate(context.Context) (ethdiagdef.PHYRateEnum, error) {
	return ethdiagdef.PHYRateRate1G, e.err
}
func (e ether) FullDuplex(context.Context) (bool, error)       { return true, e.err }
func (e ether) CarrierDetect(context.Context) (bool, error)    { return true, e.err }
func (e ether) TimeSinceReset(context.Context) (uint64, error) { return 42, e.err }

// TestParityMatterJS_EthernetNetworkDiagnostics: the generated server
// (matter.js EthernetNetworkDiagnosticsServer.ts:14) without PKTCNT /
// ERRCNT, serving the host's values; null for PHYRate, FullDuplex and
// CarrierDetect and 0 for TimeSinceReset where the host cannot tell (chip
// EthernetDiagnosticsCluster.cpp:69-121).
func TestParityMatterJS_EthernetNetworkDiagnostics(t *testing.T) {
	t.Parallel()
	optional := []datatype.AttributeID{ethdiagdef.AttrPhyRate, ethdiagdef.AttrFullDuplex, ethdiagdef.AttrCarrierDetect, ethdiagdef.AttrTimeSinceReset}
	srv, err := NewEthernetNetworkDiagnostics(EthernetNetworkDiagnosticsConfig{Version: versiontest.Profile(), Reporter: ether{}, Attributes: optional})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, ethdiagdef.Definition(versiontest.Profile()), 0)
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
	unknown, err := NewEthernetNetworkDiagnostics(EthernetNetworkDiagnosticsConfig{Version: versiontest.Profile(), Reporter: ether{errors.ErrUnsupported}, Attributes: optional})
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
	failing, err := NewEthernetNetworkDiagnostics(EthernetNetworkDiagnosticsConfig{Version: versiontest.Profile(), Reporter: ether{errors.New("the link is gone")}, Attributes: optional})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range optional {
		v, ok := failing.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
		if want := id != ethdiagdef.AttrTimeSinceReset; ok != want || v != nil && want {
			t.Errorf("attribute 0x%04X of a reader that failed = %v (%v), want null, TimeSinceReset a failed read", id, v, ok)
		}
	}
	if _, ok := unknown.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ethdiagdef.AttrPacketRxCount); ok {
		t.Error("PacketRxCount served without PKTCNT")
	}
	if _, err := NewEthernetNetworkDiagnostics(EthernetNetworkDiagnosticsConfig{Version: versiontest.Profile()}); !errors.Is(err, ErrNilReporter) {
		t.Errorf("no reporter: %v", err)
	}
	if _, err := NewEthernetNetworkDiagnostics(EthernetNetworkDiagnosticsConfig{Version: versiontest.Profile(), Reporter: ether{}, Attributes: []datatype.AttributeID{ethdiagdef.AttrPacketRxCount}}); err == nil {
		t.Error("PacketRxCount accepted without PKTCNT")
	}
}
