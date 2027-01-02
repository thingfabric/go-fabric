// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// rawOffer is a host's ProvideOffer on the raw route: session id (null
// for a new session), sdp, live view and one video stream.
func rawOffer(id spec.Nullable[uint16], sdp string, video uint16) wpdef.ProvideOfferRequest {
	return wpdef.ProvideOfferRequest{WebRtcSessionId: id, Sdp: sdp, StreamUsage: ptr(wpdef.StreamUsageEnum(3)), VideoStreams: &[]uint16{video}}
}

// rawSends records what the service's client I/O sends: the command ids
// and their fields.
type rawSends struct {
	commands []datatype.CommandID
	fields   []spec.Encodable
}

func (r *rawSends) attach(s *Service) {
	s.io = &clientIO{link: &scriptedLink{send: func(_ context.Context, _ target, _ datatype.ClusterID, command datatype.CommandID, fields spec.Encodable) (any, error) {
		r.commands = append(r.commands, command)
		r.fields = append(r.fields, fields)
		return nil, nil
	}}}
}

// TestProviderTypedCommands: each provider command is its own typed
// method. An offer goes through the session layer and returns the
// generated response; ProvideAnswer and ProvideICECandidates are sent as
// the host states them, one command each; a request the model refuses
// matches ErrInvalidArgument and sends nothing.
func TestProviderTypedCommands(t *testing.T) {
	t.Parallel()
	f := newPSFixture()
	var sent rawSends
	sent.attach(f.svc)
	p := &Provider{s: f.svc, node: cmdErrNode(t), t: target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}}

	resp, notices, err := p.ProvideOffer(t.Context(), rawOffer(spec.NullOf[uint16](), psOffer, 1), OfferOptions{})
	if err != nil || resp.WebRtcSessionId != 9 || len(notices) != 0 {
		t.Errorf("ProvideOffer = %+v, %q, %v; want session 9, no notices", resp, notices, err)
	}
	solicited, err := p.SolicitOffer(t.Context(), wpdef.SolicitOfferRequest{StreamUsage: 3, VideoStreams: &[]uint16{1}}, OfferOptions{})
	if err != nil || solicited.WebRtcSessionId != 9 {
		t.Errorf("SolicitOffer = %+v, %v; want session 9", solicited, err)
	}

	answer := wpdef.ProvideAnswerRequest{WebRtcSessionId: 9, Sdp: "v=0"}
	if err := p.ProvideAnswer(t.Context(), answer); err != nil {
		t.Fatalf("ProvideAnswer: %v", err)
	}
	cands := wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: 9, IceCandidates: []wpdef.ICECandidateStruct{
		{Candidate: "candidate:1", SdpMid: spec.ValueOf("0"), SdpmLineIndex: spec.ValueOf[uint16](0)},
		{Candidate: "candidate:2", SdpMid: spec.NullOf[string](), SdpmLineIndex: spec.ValueOf[uint16](1)},
	}}
	if err := p.ProvideICECandidates(t.Context(), cands); err != nil {
		t.Fatalf("ProvideICECandidates: %v", err)
	}
	if len(sent.commands) != 2 || sent.commands[0] != wpdef.CmdProvideAnswer || sent.commands[1] != wpdef.CmdProvideIceCandidates {
		t.Fatalf("sent %v, want ProvideAnswer then one ProvideIceCandidates", sent.commands)
	}
	if got, ok := sent.fields[1].(wpdef.ProvideIceCandidatesRequest); !ok || len(got.IceCandidates) != 2 {
		t.Errorf("candidates sent as %+v", sent.fields[1])
	}

	before := len(f.callsNow())
	bad := wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: 9, IceCandidates: []wpdef.ICECandidateStruct{{Candidate: "c", SdpMid: spec.ValueOf("")}}}
	if err := p.ProvideICECandidates(t.Context(), bad); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("ProvideICECandidates with an empty sdpMid = %v, want ErrInvalidArgument", err)
	}
	offer := rawOffer(spec.NullOf[uint16](), psOffer, 1)
	offer.VideoStreams = &[]uint16{}
	if _, _, err := p.ProvideOffer(t.Context(), offer, OfferOptions{}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("ProvideOffer with no video stream in its list = %v, want ErrInvalidArgument", err)
	}
	if _, err := p.SolicitOffer(t.Context(), wpdef.SolicitOfferRequest{StreamUsage: 3, VideoStreams: &[]uint16{}}, OfferOptions{}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("SolicitOffer with no video stream in its list = %v, want ErrInvalidArgument", err)
	}
	if len(sent.commands) != 2 || len(f.callsNow()) != before {
		t.Errorf("a refused request was sent: %v, %q", sent.commands, f.callsNow()[before:])
	}

	// A re-offer that states a field past its gate hands the notice back.
	re := rawOffer(spec.ValueOf[uint16](9), psOffer, 1)
	if _, notices, _ := p.ProvideOffer(t.Context(), re, OfferOptions{}); len(notices) != 1 || !strings.Contains(notices[0], "ProvideOffer for node 0x0000000000000005 endpoint 1 has streamUsage, videoStreams") {
		t.Errorf("re-offer notices = %q", notices)
	}
}

// TestSessionChecksItsSignalling: a session's ProvideAnswer and
// ProvideICECandidates hold their request to the model before anything
// is sent, as the raw route does.
func TestSessionChecksItsSignalling(t *testing.T) {
	t.Parallel()
	f := newPSFixture()
	var sent rawSends
	sent.attach(f.svc)
	s := &Session{Node: cmdErrNode(t), ID: 4, life: &lifecycle{}, svc: f.svc, t: target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}}
	if err := s.ProvideICECandidates(t.Context(), []wpdef.ICECandidateStruct{{Candidate: "c", SdpMid: spec.ValueOf("")}}); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "iceCandidates[0].sdpMid") {
		t.Errorf("ProvideICECandidates with an empty sdpMid = %v, want the sdpMid refused", err)
	}
	if err := s.ProvideAnswer(t.Context(), "v=0"); err != nil {
		t.Fatal(err)
	}
	if err := s.ProvideICECandidates(t.Context(), []wpdef.ICECandidateStruct{{Candidate: "c", SdpMid: spec.ValueOf("0")}}); err != nil {
		t.Fatal(err)
	}
	if len(sent.commands) != 2 || sent.commands[0] != wpdef.CmdProvideAnswer || sent.commands[1] != wpdef.CmdProvideIceCandidates {
		t.Errorf("sent %v, want ProvideAnswer then ProvideIceCandidates", sent.commands)
	}
}

// TestProviderContractRefusesWhatTheModelDoesNot: the contract walks the
// encoded request, so a member the model does not state, a null where the
// field is not nullable and a mandatory field left out are refused —
// requests no generated type encodes, which the contract still refuses
// rather than forward.
func TestProviderContractRefusesWhatTheModelDoesNot(t *testing.T) {
	t.Parallel()
	c := testModel.contracts[cmdProvideAnswer]
	member := func(id uint8, el tlv.Element) spec.Node {
		el.Tag = tlv.ContextTag(id)
		return spec.Node{El: el}
	}
	session := member(0, tlv.Element{Type: tlv.TypeUnsignedInt1, Uint: 1})
	sdp := member(1, tlv.Element{Type: tlv.TypeUTF8Str1, String: "v=0"})
	for _, tc := range []struct {
		name    string
		members []spec.Node
		want    string
	}{
		{"a member the model does not state", []spec.Node{session, sdp, member(9, tlv.Element{Type: tlv.TypeBoolTrue, Bool: true})}, "ProvideAnswer states field 9, which the model does not"},
		{"null where the field is not nullable", []spec.Node{session, member(1, tlv.Element{Type: tlv.TypeNull, IsNull: true})}, "sdp must not be null"},
		{"a mandatory field left out", []spec.Node{session}, "ProvideAnswer requires sdp"},
	} {
		_, err := c.check(spec.Node{El: tlv.Element{Type: tlv.TypeStructure}, Children: tc.members}, cmdProvideAnswer, "")
		if got := refusalText(t, err); got != tc.want {
			t.Errorf("%s: refusal %q, want %q", tc.name, got, tc.want)
		}
	}
	if stated, err := c.check(spec.Node{El: tlv.Element{Type: tlv.TypeStructure}, Children: []spec.Node{session, sdp}}, cmdProvideAnswer, ""); err != nil || len(stated) != 2 {
		t.Errorf("a whole request: %v, %v", stated, err)
	}
}

// TestProviderCommandsWithoutNoticesHaveNoGates: a command whose method
// hands no notices back may not carry a field gated on another's null —
// the contracts refuse to load such a model.
func TestProviderCommandsWithoutNoticesHaveNoGates(t *testing.T) {
	t.Parallel()
	for _, name := range providerCommandNames {
		if _, ok := testModel.contracts[name]; !ok {
			t.Errorf("no contract for %s", name)
		}
	}
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "ProvideOffer.StreamUsage on WebRTCSessionID") {
			t.Errorf("recovered %v, want the gated StreamUsage named", r)
		}
	}()
	requireNoGates(cmdProvideOffer, testModel.contracts[cmdProvideOffer])
}
