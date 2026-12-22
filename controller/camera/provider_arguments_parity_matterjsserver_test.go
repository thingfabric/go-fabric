// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/datatype"
)

// The cases of matterjs-server's
// packages/ws-controller/test/WebRtcProviderArgumentsTest.ts:42-463 at
// 0bd06f2 that hold a provider command to the cluster's model, ported by
// meaning onto the typed requests the raw route ([Provider]) takes: a
// logged warning is a notice of the result. The cases that hold the
// matching of a client's JSON payload — its keys, spellings, JSON types
// and nulls — are the host's, which parses that payload
// (script/testparity/matterjsserver_register.json lists them as left,
// host-server).

func ptr[T any](v T) *T { return &v }

// refusalText is the text of the argumentError err is.
func refusalText(t *testing.T, err error) string {
	t.Helper()
	var ae *argumentError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want an argument refusal", err)
	}
	return ae.msg
}

// providerRefusal is the text checkRequest refuses req with.
func providerRefusal(t *testing.T, name string, req spec.Encodable) string {
	t.Helper()
	_, err := checkRequest(name, req, "")
	return refusalText(t, err)
}

// providerNotices are the notices checkRequest gives req, as the test's
// log capture collects the boundary's warnings.
func providerNotices(t *testing.T, name string, req spec.Encodable, target string) []string {
	t.Helper()
	notices, err := checkRequest(name, req, target)
	if err != nil {
		t.Fatalf("%s %+v: %v", name, req, err)
	}
	return notices
}

// reOffer is a re-offer of session 7.
func reOffer() wpdef.ProvideOfferRequest {
	return wpdef.ProvideOfferRequest{WebRtcSessionId: spec.ValueOf[uint16](7), Sdp: "v=0"}
}

// firstOffer is a new session's offer.
func firstOffer() wpdef.ProvideOfferRequest {
	return wpdef.ProvideOfferRequest{WebRtcSessionId: spec.NullOf[uint16](), Sdp: "v=0"}
}

// TestProviderArgumentsBothRoutesParityMatterjsServer is describe("one
// boundary for both routes") (WebRtcProviderArgumentsTest.ts:43-96,
// matterjs-server at 0bd06f2), its refusal case: a start's ICE servers
// and a raw offer's go through one check (validateICEServer), so the same
// server is refused in the same words, the field named as each route
// names it. The case that converts the documented JSON shape is the
// host's.
func TestProviderArgumentsBothRoutesParityMatterjsServer(t *testing.T) {
	t.Run("refuses the same malformed ice_servers entry on either route", func(t *testing.T) {
		for _, s := range []wpdef.ICEServerStruct{
			{Urls: []string{strings.Repeat("x", iceServerLimits.maxURLLength+1)}},
			{Urls: []string{"stun:a.example"}, Username: ptr("")},
			{},
		} {
			managed := refusalText(t, validateICEServers([]wpdef.ICEServerStruct{s}))
			req := firstOffer()
			req.IceServers = &[]wpdef.ICEServerStruct{s}
			raw := providerRefusal(t, cmdProvideOffer, req)
			if want := strings.Replace(managed, "ICEServers", "iceServers", 1); raw != want {
				t.Errorf("raw refusal %q, managed %q", raw, managed)
			}
		}
	})
}

// TestProviderArgumentsGatedFieldsParityMatterjsServer is describe("fields
// a re-offer states past their gate") (WebRtcProviderArgumentsTest.ts:98-207,
// matterjs-server at 0bd06f2).
func TestProviderArgumentsGatedFieldsParityMatterjsServer(t *testing.T) {
	t.Run("forwards a re-offer's stream lists as stated and says so", func(t *testing.T) {
		req := reOffer()
		req.VideoStreams, req.AudioStreams = &[]uint16{1}, &[]uint16{2}
		notices := providerNotices(t, cmdProvideOffer, req, "")
		if len(notices) != 1 {
			t.Fatalf("notices = %q, want one", notices)
		}
		for _, part := range []string{"ProvideOffer", "webRtcSessionId is 7", "videoStreams, audioStreams"} {
			if !strings.Contains(notices[0], part) {
				t.Errorf("notice %q lacks %q", notices[0], part)
			}
		}
	})
	// streamUsage is no stream list; it is here because its conformance names
	// the session id.
	t.Run("reports streamUsage on a re-offer, which no list of stream fields would carry", func(t *testing.T) {
		req := reOffer()
		req.StreamUsage = ptr(wpdef.StreamUsageEnum(4))
		notices := providerNotices(t, cmdProvideOffer, req, "")
		if len(notices) != 1 || !strings.Contains(notices[0], "has streamUsage, and webRtcSessionId is 7") {
			t.Errorf("notices = %q", notices)
		}
	})
	// metadataEnabled's conformance ends with the condition, without an
	// alternative; the field is sent even so.
	t.Run("reports metadataEnabled on a re-offer", func(t *testing.T) {
		req := reOffer()
		req.MetadataEnabled = ptr(true)
		notices := providerNotices(t, cmdProvideOffer, req, "")
		if len(notices) != 1 || !strings.Contains(notices[0], "has metadataEnabled, and webRtcSessionId is 7") {
			t.Errorf("notices = %q", notices)
		}
	})
	// videoStreamId is optional ("O, D") and depends on nothing, so it gives
	// no notice.
	t.Run("says nothing for a field whose conformance names no condition", func(t *testing.T) {
		req := reOffer()
		req.VideoStreamId = &spec.Nullable[uint16]{Value: 3}
		if n := providerNotices(t, cmdProvideOffer, req, ""); len(n) != 0 {
			t.Errorf("notices = %q", n)
		}
	})
	t.Run("names the node and endpoint it was given", func(t *testing.T) {
		req := reOffer()
		req.VideoStreams = &[]uint16{1}
		n := providerNotices(t, cmdProvideOffer, req, "node 0x0000000000000042 endpoint 1")
		if len(n) == 0 || !strings.Contains(n[0], "ProvideOffer for node 0x0000000000000042 endpoint 1 has videoStreams") {
			t.Errorf("notices = %q", n)
		}
	})
	t.Run("says nothing for a first offer, whose webRtcSessionId is null", func(t *testing.T) {
		req := firstOffer()
		req.StreamUsage, req.VideoStreams = ptr(wpdef.StreamUsageEnum(4)), &[]uint16{1}
		if n := providerNotices(t, cmdProvideOffer, req, ""); len(n) != 0 {
			t.Errorf("notices = %q", n)
		}
	})
	// A SolicitOffer has no session id for a field to depend on, which is why
	// its method hands no notices back (noticeCommands).
	t.Run("says nothing for SolicitOffer", func(t *testing.T) {
		req := wpdef.SolicitOfferRequest{StreamUsage: 4, VideoStreams: &[]uint16{1}}
		if n := providerNotices(t, cmdSolicitOffer, req, ""); len(n) != 0 {
			t.Errorf("notices = %q", n)
		}
	})
}

// TestProviderICECandidatesParityMatterjsServer is the ice_candidates
// cases of describe("toProviderCommandFields")
// (WebRtcProviderArgumentsTest.ts:263-324, matterjs-server at 0bd06f2),
// held against CheckProviderRequest, the check a host makes when the
// command arrives (issue 748): the refusal is ErrInvalidArgument with the
// text the raw route refuses the same request with, and nothing is sent.
// The cases of an unknown member, a member left out and an sdpMLineIndex
// past uint16 cannot be stated in the typed ICECandidateStruct; they are
// the JSON form's (script/testparity/matterjsserver_register.json, left,
// host-server).
func TestProviderICECandidatesParityMatterjsServer(t *testing.T) {
	candidate := func(c string, sdpMid spec.Nullable[string]) wpdef.ICECandidateStruct {
		return wpdef.ICECandidateStruct{Candidate: c, SdpMid: sdpMid, SdpmLineIndex: spec.ValueOf[uint16](0)}
	}
	cases := []struct {
		name       string
		candidates []wpdef.ICECandidateStruct
		refusal    string // "" accepts
	}{
		// SdpMid has a minimum of 1 and no maximum
		// (WebRtcProviderArgumentsTest.ts:263-271, matterjs-server at
		// 0bd06f2).
		{"refuses an sdpMid below its floor", []wpdef.ICECandidateStruct{candidate("candidate:1", spec.ValueOf(""))}, "iceCandidates[0].sdpMid must be at least 1 characters"},
		// This module's: the refusal names the entry it holds.
		{"names the entry the floor refuses", []wpdef.ICECandidateStruct{candidate("candidate:1", spec.ValueOf("0")), candidate("candidate:2", spec.ValueOf(""))}, "iceCandidates[1].sdpMid must be at least 1 characters"},
		// The model limits a Candidate neither way, and neither does the
		// controller (WebRtcProviderArgumentsTest.ts:273-281, matterjs-server
		// at 0bd06f2).
		{"accepts an empty candidate", []wpdef.ICECandidateStruct{candidate("", spec.ValueOf("0"))}, ""},
		// A null sdpMid is the struct's own (SdpMid: M, min 1, X — nullable).
		{"accepts a null sdpMid", []wpdef.ICECandidateStruct{candidate("candidate:1", spec.NullOf[string]())}, ""},
		// The field's minimum (WebRtcProviderArgumentsTest.ts:318-324,
		// matterjs-server at 0bd06f2).
		{"refuses the empty ice_candidates list the field's minimum forbids", nil, "iceCandidates takes 1 or more entries"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The session id is unknown while the session starts: any
			// value of its type is the model's.
			req := wpdef.ProvideIceCandidatesRequest{IceCandidates: tc.candidates}
			err := CheckProviderRequest(req)
			if tc.refusal == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("err = %v, want ErrInvalidArgument", err)
			}
			if msg := refusalText(t, err); msg != tc.refusal {
				t.Errorf("refusal %q, want %q", msg, tc.refusal)
			}
			// The raw route refuses the same request in the same words
			// and sends nothing: one rule set.
			f := newPSFixture()
			p := &Provider{s: f.svc, t: target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}}
			req.WebRtcSessionId = 1
			if err := p.ProvideICECandidates(t.Context(), req); err == nil || err.Error() != tc.refusal {
				t.Errorf("Provider.ProvideICECandidates = %v, want %q", err, tc.refusal)
			}
			if calls := f.callsNow(); len(calls) != 0 {
				t.Errorf("calls = %q, want none", calls)
			}
		})
	}
}

// TestProviderArgumentsFieldsParityMatterjsServer is
// describe("toProviderCommandFields") (WebRtcProviderArgumentsTest.ts:209-462,
// matterjs-server at 0bd06f2), its cases of the model's bounds and of the
// controller-owned originating endpoint; its ice_candidates cases are
// TestProviderICECandidatesParityMatterjsServer's.
func TestProviderArgumentsFieldsParityMatterjsServer(t *testing.T) {
	t.Run("drops a client-supplied originatingEndpointId", func(t *testing.T) {
		f := newPSFixture()
		p := &Provider{s: f.svc, t: target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}}
		if _, err := p.SolicitOffer(t.Context(), wpdef.SolicitOfferRequest{StreamUsage: 3, OriginatingEndpointId: 99, VideoStreams: &[]uint16{1}}); err != nil {
			t.Fatal(err)
		}
		calls := f.callsNow()
		if len(calls) == 0 || !strings.Contains(calls[0], fmt.Sprintf("OriginatingEndpointId:%d ", psRequestorEP)) {
			t.Errorf("calls = %q, want the requestor's endpoint %d as the originating endpoint", calls, psRequestorEP)
		}
	})
	t.Run("bounds every number by the field it becomes", func(t *testing.T) {
		// Caid is the one number whose constraint narrows its type.
		req := firstOffer()
		req.IceServers = &[]wpdef.ICEServerStruct{{Urls: []string{"stun:a.example"}, Caid: ptr(uint16(65535))}}
		if msg := providerRefusal(t, cmdProvideOffer, req); msg != "iceServers[0].caid must be an integer between 0 and 65534" {
			t.Errorf("refusal %q", msg)
		}
	})
	t.Run("bounds every list by the length the field takes", func(t *testing.T) {
		req := firstOffer()
		req.VideoStreams = &[]uint16{}
		if msg := providerRefusal(t, cmdProvideOffer, req); msg != "videoStreams takes 1 to 16 entries" {
			t.Errorf("refusal %q", msg)
		}
		req = firstOffer()
		servers := make([]wpdef.ICEServerStruct, iceServerLimits.maxServers+1)
		req.IceServers = &servers
		if msg := providerRefusal(t, cmdProvideOffer, req); msg != "iceServers takes 0 to 10 entries" {
			t.Errorf("refusal %q", msg)
		}
	})
	t.Run("bounds every string by the length the field takes", func(t *testing.T) {
		req := firstOffer()
		req.IceTransportPolicy = ptr(strings.Repeat("x", 17))
		if msg := providerRefusal(t, cmdProvideOffer, req); msg != "iceTransportPolicy must be 1 to 16 characters" {
			t.Errorf("refusal %q", msg)
		}
		// sdp has no limit in the model.
		req = firstOffer()
		req.Sdp = ""
		if _, err := checkRequest(cmdProvideOffer, req, ""); err != nil {
			t.Errorf("refused an empty sdp: %v", err)
		}
	})
}
