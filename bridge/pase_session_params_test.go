// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// TestPaseAdapterAdvertisesItsSessionParameters: PBKDFParamResponse tag 5
// carries the configured parameters, those Sigma2
// advertises (matter.js PaseServer.ts:158 and CaseServer.ts:280 both send
// `sessions.sessionParameters`), and an adapter without any refuses the
// request: the parameters state the node's Matter version, which it cannot
// guess (ADR 0039).
func TestPaseAdapterAdvertisesItsSessionParameters(t *testing.T) {
	t.Parallel()
	initRand := make([]byte, spake2.PBKDFRandomSize)
	respond := func(stated *sessionparams.Parameters) spake2.PBKDFParamResponse {
		t.Helper()
		a := NewPaseAdapter(PaseConfig{Iterations: 1000, Salt: []byte("SPAKE2P Key Salt"), SessionID: 1, SessionParameters: stated})
		_, respBytes, err := replyParts(a.ProcessPBKDFParamRequest(buildTestPBKDFParamRequest(t, initRand)))
		if err != nil {
			t.Fatalf("ProcessPBKDFParamRequest: %v", err)
		}
		resp, err := spake2.DecodePBKDFParamResponse(respBytes)
		if err != nil {
			t.Fatalf("DecodePBKDFParamResponse: %v", err)
		}
		return resp
	}
	bare := NewPaseAdapter(PaseConfig{Iterations: 1000, Salt: []byte("SPAKE2P Key Salt"), SessionID: 1})
	if _, err := bare.ProcessPBKDFParamRequest(buildTestPBKDFParamRequest(t, initRand)); !errors.Is(err, ErrSessionParametersMissing) {
		t.Fatalf("an adapter without session parameters: %v, want ErrSessionParametersMissing", err)
	}
	if got, want := respond(ownParameters()).ResponderSessionParams, DefaultSessionParameters(versiontest.Profile()); got == nil || *got != want {
		t.Fatalf("default tag 5 = %+v, want %+v", got, want)
	}
	custom := SessionParametersFor(versiontest.Profile(), sessionparams.TransportTCPServer, 0)
	if got := respond(&custom).ResponderSessionParams; got == nil || *got != custom || got.MaxTCPMessageSize != sessionparams.DefaultMaxTCPMessageSize {
		t.Fatalf("configured tag 5 = %+v, want %+v", got, custom)
	}
	if got := respond(&sessionparams.Parameters{}).ResponderSessionParams; got != nil {
		t.Fatalf("empty structure must omit tag 5, got %+v", got)
	}
}

// TestSessionParametersForStatesTCPOnlyWhenOffered: the node's defaults
// name no transport; with a TCP role the bitmap and the size bound are
// stated (supportedTransports and maxTcpMessageSize,
// SessionParameters.ts:58-73), the host's bound winning.
func TestSessionParametersForStatesTCPOnlyWhenOffered(t *testing.T) {
	t.Parallel()
	if d := DefaultSessionParameters(versiontest.Profile()); d.SupportedTransports != 0 || d.MaxTCPMessageSize != 0 {
		t.Fatalf("defaults state transports: %+v", d)
	}
	if p := SessionParametersFor(versiontest.Profile(), 0, 9000); p.MaxTCPMessageSize != 0 {
		t.Fatalf("size stated without TCP: %+v", p)
	}
	p := SessionParametersFor(versiontest.Profile(), sessionparams.TransportTCPClient|sessionparams.TransportTCPServer, 9000)
	if p.SupportedTransports != sessionparams.TransportTCPClient|sessionparams.TransportTCPServer || p.MaxTCPMessageSize != 9000 {
		t.Fatalf("%+v", p)
	}
	if p.MaxPathsPerInvoke != DefaultSessionParameters(versiontest.Profile()).MaxPathsPerInvoke {
		t.Fatal("the other fields must stay the defaults")
	}
}
