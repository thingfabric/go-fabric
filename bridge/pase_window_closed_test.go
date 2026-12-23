// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestPBKDFParamRequestOnAClosedWindowIsAnsweredInvalidParam: a
// PBKDFParamRequest that meets no PASE acceptor — the window closed, open
// without one, or none attached — is answered with a failure report
// (GeneralFailure, InvalidParameter) and begins nothing: no claim, no
// counted failure. matter.js sends InvalidParam when no PASE server is set
// (SecureChannelProtocol.ts:122-128 at effbe2151). The control: an acceptor
// attached while the window is closed runs the handshake.
func TestPBKDFParamRequestOnAClosedWindowIsAnsweredInvalidParam(t *testing.T) {
	t.Parallel()
	request := buildTestPBKDFParamRequest(t, bytes.Repeat([]byte{0x22}, 32))
	const exchange = uint16(0x3100)
	key := HandshakeKey{InitiatorNodeID: 0xD00D, ExchangeID: datatype.ExchangeID(exchange)}

	for name, window := range map[string]func(t *testing.T) *CommissioningWindow{
		"closed window": func(*testing.T) *CommissioningWindow { return NewDisarmedWindowForTest() },
		"no window":     func(*testing.T) *CommissioningWindow { return nil },
		"open window": func(t *testing.T) *CommissioningWindow {
			t.Helper()
			w := NewDisarmedWindowForTest()
			if err := w.OpenOwnWindow(t.Context(), 0); err != nil {
				t.Fatal(err)
			}
			return w
		},
	} {
		t.Run(name+", no acceptor", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				r := newUnsecuredRig(t)
				if w := window(t); w != nil {
					r.b.AttachCommissioningWindow(w)
				}
				peer := newPipelinePeer(t, r.b, r.net, 0xD00D)
				_ = peer.send(mrp.SCOpcodePBKDFParamRequest, datatype.ExchangeID(exchange), request, nil)
				body, _, _ := peer.recv(mrp.SCOpcodeStatusReport, "the StatusReport")
				if sr, ok := mrp.DecodeStatusReport(body); !ok || sr.General != mrp.GeneralStatusFailure || sr.Protocol != uint16(mrp.SecureChannelStatusInvalidParam) {
					t.Fatalf("StatusReport general %#x protocol %#x, want GeneralFailure / InvalidParameter", sr.General, sr.Protocol)
				}
				if got := r.b.gate.attempts(); got != 0 {
					t.Fatalf("PASE failures = %d, want 0", got)
				}
				if r.b.paseHandshakeOfAnother(HandshakeKey{}) {
					t.Fatal("the refused request took the single-active-PASE claim")
				}
			})
		})
	}

	t.Run("closed window, acceptor attached", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newUnsecuredRig(t)
			r.b.AttachCommissioningWindow(NewDisarmedWindowForTest())
			a := newPaseAdapterWithVerifier(t)
			a.setPBKDFParams(1000, []byte("SPAKE2P Key Salt"), 1)
			r.b.attachSharedPaseHandler(a)
			peer := newPipelinePeer(t, r.b, r.net, 0xD00D)
			_ = peer.send(mrp.SCOpcodePBKDFParamRequest, datatype.ExchangeID(exchange), request, nil)
			peer.recv(mrp.SCOpcodePBKDFParamResponse, "the PBKDFParamResponse")
			if !r.b.paseHandshakeOfAnother(HandshakeKey{InitiatorNodeID: 0xD00D, ExchangeID: datatype.ExchangeID(exchange + 1)}) {
				t.Fatalf("the handshake %+v holds no claim", key)
			}
		})
	})
}

// paseListingRegistry is a session registry that lists one live PASE
// session and closes nothing.
type paseListingRegistry struct {
	registryDefaults
	id uint16
}

func (paseListingRegistry) Close(datatype.SessionID) error { return nil }
func (paseListingRegistry) CloseAllGraceful(time.Time) int { return 0 }
func (r paseListingRegistry) Sessions() []operational.SessionInfo {
	return []operational.SessionInfo{{SessionID: datatype.SessionID(r.id), IsPASE: true}}
}

// TestPBKDFParamRequestOnAClosedWindowBesideALivePASESession: the window's
// timer closes the window and leaves a PASE session alive; a
// PBKDFParamRequest then meets the closed window first and is answered
// InvalidParameter, as matter.js answers it with no PASE server set
// whatever sessions remain (SecureChannelProtocol.ts:121-129 at effbe2151).
func TestPBKDFParamRequestOnAClosedWindowBesideALivePASESession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		r.b.AttachCommissioningWindow(NewDisarmedWindowForTest())
		r.b.mu.Lock()
		r.b.sessionRegistry = paseListingRegistry{id: 9}
		r.b.mu.Unlock()
		if !r.b.paseSessionExists() {
			t.Fatal("the stub registry's PASE session is not seen")
		}
		peer := newPipelinePeer(t, r.b, r.net, 0xD00E)
		_ = peer.send(mrp.SCOpcodePBKDFParamRequest, 0x3200, buildTestPBKDFParamRequest(t, bytes.Repeat([]byte{0x23}, 32)), nil)
		body, _, _ := peer.recv(mrp.SCOpcodeStatusReport, "the window-closed StatusReport")
		if len(body) < 8 || mrp.SecureChannelStatusCode(binary.LittleEndian.Uint16(body[6:8])) != mrp.SecureChannelStatusInvalidParam {
			t.Fatalf("StatusReport body %x, want InvalidParameter", body)
		}
	})
}
