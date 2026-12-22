// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/tlv"
)

// overBytes is a string of max/2+1 "é" (two UTF-8 bytes, one UTF-16
// unit each): within max counted in UTF-16 code units, over it in bytes.
func overBytes(maxLength int) string { return strings.Repeat("é", maxLength/2+1) }

// TestStringBoundsCountBytes holds R3-err-3651 (decision 554, decision 294
// "UTF-8 bytes everywhere"): every Matter string bound the camera
// boundary checks counts UTF-8 bytes, as the generated decoder of the
// camera's request does (spec.StringLength), so a non-ASCII string over
// its byte bound is refused as an argument (ErrInvalidArgument) before it
// is sent, and one within it is not.
func TestStringBoundsCountBytes(t *testing.T) {
	t.Parallel()

	// The standing guard: every string field with a length ceiling of
	// every provider command and of the ICE candidate struct, by the
	// check the contract builds for it.
	fields := make([]spec.Field, 0, len(wpdef.ICECandidateStructDef.Fields))
	for _, name := range providerCommandNames {
		fields = append(fields, requestFields(name)...)
	}
	fields = append(fields, wpdef.ICECandidateStructDef.Fields...)
	str := func(s string) spec.Node { return spec.Node{El: tlv.Element{Type: tlv.TypeUTF8Str2, String: s}} }
	checked := 0
	for i := range fields {
		f := &fields[i]
		if f.Type.Kind != spec.KindString || !f.Constraint.Max.IsInt() {
			continue
		}
		checked++
		maxLength := int(f.Constraint.Max.Int)
		if err := checkFor(f)(str(overBytes(maxLength)), f.Name); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s (max %d): %d bytes refused with %v, want ErrInvalidArgument", f.Name, maxLength, len(overBytes(maxLength)), err)
		}
		if within := strings.Repeat("é", maxLength/2); within != "" {
			if err := checkFor(f)(str(within), f.Name); err != nil {
				t.Errorf("%s (max %d): %d bytes refused: %v", f.Name, maxLength, len(within), err)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no bounded string field found: the guard checks nothing")
	}

	// The typed requests end to end.
	policy := overBytes(iceServerLimits.maxTransportPolicyLength)
	for cmd, req := range map[string]spec.Encodable{
		cmdSolicitOffer: wpdef.SolicitOfferRequest{StreamUsage: 3, IceTransportPolicy: &policy},
		cmdProvideOffer: wpdef.ProvideOfferRequest{WebRtcSessionId: spec.NullOf[uint16](), Sdp: "v=0", StreamUsage: ptr(wpdef.StreamUsageEnum(3)), IceTransportPolicy: &policy},
	} {
		if _, err := checkRequest(cmd, req, ""); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s iceTransportPolicy: %v, want ErrInvalidArgument", cmd, err)
		}
	}

	// ICEServerStruct, on the raw route and on a start.
	servers := map[string]wpdef.ICEServerStruct{
		"urls":       {Urls: []string{overBytes(iceServerLimits.maxURLLength)}},
		"username":   {Urls: []string{"stun:x"}, Username: ptr(overBytes(iceServerLimits.maxUsernameLength))},
		"credential": {Urls: []string{"stun:x"}, Credential: ptr(overBytes(iceServerLimits.maxCredentialLength))},
	}
	for name, s := range servers {
		req := wpdef.SolicitOfferRequest{StreamUsage: 3, IceServers: &[]wpdef.ICEServerStruct{s}}
		if _, err := checkRequest(cmdSolicitOffer, req, ""); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("raw iceServers %s: %v, want ErrInvalidArgument", name, err)
		}
		if err := validateICEServers([]wpdef.ICEServerStruct{s}); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("typed ICEServers %s: %v, want ErrInvalidArgument", name, err)
		}
	}
	if _, err := cmdErrStart(t, func(r *StartRequest) {
		r.ICETransportPolicy = ICETransportPolicy(overBytes(iceServerLimits.maxTransportPolicyLength))
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("typed ICETransportPolicy: %v, want ErrInvalidArgument", err)
	}
}
