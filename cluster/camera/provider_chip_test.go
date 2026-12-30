// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// WebRtcTransportProvider: a port of connectedhomeip
// src/app/clusters/webrtc-transport-provider-server/tests/
// TestWebRTCTransportProviderCluster.cpp by meaning: the attribute
// and session-table cases, all it had at 6170af84; the line numbers are at
// 043d5633. Its four later cases (TestFabricRemovedTearsDownSessions,
// TestCurrentSessionsOwnsStreamLists,
// TestReOfferPreservesAndUpdatesOwnedStreamLists,
// TestReOfferPassesStreamsToDelegate) are not among them. The handler paths
// are in provider_rules_test.go. MockWebRTCTransportProviderDelegate
// (TestWebRTCTransportProviderCluster.cpp:55-193) is mockProvider.
package camera_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/datatype"
)

// mockProvider is the ProviderPort: it builds the session the server
// stores from the arguments, and records the signals.
type mockProvider struct {
	mu       sync.Mutex
	offers   []wpdef.OfferArgs
	answers  []string
	ice      int
	ended    []uint16
	deferred bool
	err      error
}

func (m *mockProvider) session(args wpdef.OfferArgs) wpdef.WebRTCSessionStruct {
	s := wpdef.WebRTCSessionStruct{
		Id: args.SessionID, PeerNodeId: args.PeerNodeID, PeerEndpointId: args.OriginatingEndpointID,
		StreamUsage: args.StreamUsage, FabricIndex: args.FabricIndex, VideoStreams: args.VideoStreams, AudioStreams: args.AudioStreams,
	}
	if args.VideoStreams != nil && len(*args.VideoStreams) > 0 {
		v := spec.ValueOf((*args.VideoStreams)[0])
		s.VideoStreamId = &v
	}
	return s
}

func (m *mockProvider) SolicitOffer(_ context.Context, args wpdef.OfferArgs) (session wpdef.WebRTCSessionStruct, deferred bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return wpdef.WebRTCSessionStruct{}, false, m.err
	}
	m.offers = append(m.offers, args)
	return m.session(args), m.deferred, nil
}

func (m *mockProvider) ProvideOffer(_ context.Context, args wpdef.OfferArgs) (wpdef.WebRTCSessionStruct, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return wpdef.WebRTCSessionStruct{}, m.err
	}
	m.offers = append(m.offers, args)
	return m.session(args), nil
}

func (m *mockProvider) ProvideAnswer(_ context.Context, _ uint16, sdp string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answers = append(m.answers, sdp)
	return m.err
}

func (m *mockProvider) ProvideIceCandidates(context.Context, uint16, []wpdef.ICECandidateStruct) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ice++
	return m.err
}

func (m *mockProvider) EndSession(_ context.Context, id uint16, _ wpdef.WebRTCEndReasonEnum) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ended = append(m.ended, id)
	return m.err
}

func newProvider(t *testing.T, streams camera.StreamSource, edit ...func(*camera.ProviderConfig)) (*camera.Provider, *mockProvider) {
	t.Helper()
	m := &mockProvider{}
	cfg := camera.ProviderConfig{Version: versiontest.Profile(), Port: m, Streams: streams}
	for _, e := range edit {
		e(&cfg)
	}
	p, err := camera.NewProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p, m
}

// TestProviderAttributes (TestWebRTCTransportProviderCluster.cpp:202-209): CurrentSessions and the globals.
func TestProviderAttributes(t *testing.T) {
	p, _ := newProvider(t, nil)
	if !slices.Contains(p.MatterDescribe().Attributes, wpdef.AttrCurrentSessions) {
		t.Fatalf("AttributeList %v", p.MatterDescribe().Attributes)
	}
}

// TestProviderCommands (TestWebRTCTransportProviderCluster.cpp:211-225): the five commands; the two responses
// generated.
func TestProviderCommands(t *testing.T) {
	p, _ := newProvider(t, nil)
	want := []datatype.CommandID{wpdef.CmdSolicitOffer, wpdef.CmdProvideOffer, wpdef.CmdProvideAnswer, wpdef.CmdProvideIceCandidates, wpdef.CmdEndSession}
	if got := slices.Sorted(slices.Values(p.MatterDescribe().AcceptedCommands)); !slices.Equal(got, want) {
		t.Fatalf("AcceptedCommandList %v", got)
	}
	if got := slices.Sorted(slices.Values(p.MatterDescribe().GeneratedCommands)); !slices.Equal(got, []datatype.CommandID{wpdef.CmdSolicitOfferResponse, wpdef.CmdProvideOfferResponse}) {
		t.Fatalf("GeneratedCommandList %v", got)
	}
}

// TestProviderCurrentSessionsAttribute (TestWebRTCTransportProviderCluster.cpp:227-236).
func TestProviderCurrentSessionsAttribute(t *testing.T) {
	p, _ := newProvider(t, nil)
	if len(p.Sessions()) != 0 {
		t.Fatal("a new provider holds sessions")
	}
}

// TestProviderSessionManagement (TestWebRTCTransportProviderCluster.cpp:238-252): removing an unknown session
// is safe.
func TestProviderSessionManagement(t *testing.T) {
	p, _ := newProvider(t, nil)
	p.RemoveSession(context.Background(), 999)
	if len(p.Sessions()) != 0 {
		t.Fatal("RemoveSession made a session")
	}
}

// TestProviderReadCurrentSessions (TestWebRTCTransportProviderCluster.cpp:254-273).
func TestProviderReadCurrentSessions(t *testing.T) {
	p, _ := newProvider(t, nil)
	v, ok := p.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wpdef.AttrCurrentSessions)
	var got []wpdef.WebRTCSessionStruct
	if !ok || !spec.Assign(&got, v) || len(got) != 0 {
		t.Fatalf("CurrentSessions %v %v", v, ok)
	}
}

// TestProviderReadClusterRevision (TestWebRTCTransportProviderCluster.cpp:275-292).
func TestProviderReadClusterRevision(t *testing.T) {
	p, _ := newProvider(t, nil)
	v, ok := p.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFD)
	var got uint16
	if !ok || !spec.Assign(&got, v) || got != wpdef.Definition(versiontest.Profile()).Revision {
		t.Fatalf("ClusterRevision %v", v)
	}
}

// TestProviderReadUnsupportedAttribute (TestWebRTCTransportProviderCluster.cpp:294-311).
func TestProviderReadUnsupportedAttribute(t *testing.T) {
	p, _ := newProvider(t, nil)
	if _, ok := p.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFF); ok {
		t.Fatal("attribute 0xFFFF read")
	}
}
