// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestPeerSessionInvokeFalseFlags: a command the node sends itself, as its
// OTA requestor does, states the node's revision and leaves its false
// request flags out only where both the node and the peer are at Interaction
// Model revision 14 or later (ADR 0039).
func TestPeerSessionInvokeFalseFlags(t *testing.T) {
	t.Parallel()
	preview := versiontest.Preview()
	stated := func(v *schema.VersionProfile) *sessionparams.Parameters {
		p := DefaultSessionParameters(v)
		return &p
	}
	for name, tc := range map[string]struct {
		own         *schema.VersionProfile
		peer, known *sessionparams.Parameters
		flags       bool
	}{
		"1.6 to 1.6":                 {versiontest.Profile(), stated(versiontest.Profile()), nil, true},
		"1.6 to the preview":         {versiontest.Profile(), stated(preview), nil, true},
		"the preview to 1.6":         {preview, stated(versiontest.Profile()), nil, true},
		"the preview to one unknown": {preview, nil, nil, true},
		"the preview to the preview": {preview, stated(preview), nil, false},
		// A resumption whose answer states nothing: the record's.
		"resumed, the record at the preview":              {preview, nil, stated(preview), false},
		"resumed, the record at 1.6":                      {preview, nil, stated(versiontest.Profile()), true},
		"resumed, the answer at 1.6 replaces the preview": {preview, stated(versiontest.Profile()), stated(preview), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				fab := newResumeFabric(t)
				nw := newTestNet()
				peer := newOtaProviderPeer(t, nw, fab, nil)
				sent := make(chan []byte, 1)
				peer.fakeController.mu.Lock()
				answer := peer.secureHook
				peer.secureHook = func(hdr *message.Header, proto message.ProtocolHeader, payload []byte) bool {
					if proto.ProtocolID == im.InteractionModelProtocolID && proto.Opcode == im.OpcodeInvokeRequest {
						sent <- bytes.Clone(payload)
					}
					return answer(hdr, proto, payload)
				}
				peer.fakeController.mu.Unlock()
				dev := startResumeDevice(t, nw, newMemSubscriptionStore(), func(br *Bridge, sessions *operational.Manager) {
					br.cfg.Version = tc.own
					br.snapshotter = snapshotAt(tc.own)
					br.AttachCaseInitiatorProvider(statingInitiatorProvider(fab, sessions, tc.peer, tc.known))
					br.AttachOperationalResolver(staticResolver{addr: peer.addr})
				})
				peer.setBridge(dev.addr(t))
				s, err := connectPeerForTest(t.Context(), dev.br, resumeFabricIndex, datatype.NodeID(resumeCtrlNode))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Invoke(t.Context(), 0, provdef.ClusterID, provdef.CmdNotifyUpdateApplied, provdef.NotifyUpdateAppliedRequest{UpdateToken: []byte("token-12345678"), SoftwareVersion: 2}); err != nil {
					t.Fatal(err)
				}
				dec := tlv.NewDecoder(<-sent)
				el, err := dec.Next()
				if err != nil {
					t.Fatal(err)
				}
				msg, err := spec.ReadContainer(dec, el)
				if err != nil {
					t.Fatal(err)
				}
				tags := map[uint8]uint64{}
				for _, c := range msg.Children {
					tags[uint8(c.El.Tag.Number)] = c.El.Uint
				}
				_, suppress := tags[0]
				_, timed := tags[1]
				if suppress != tc.flags || timed != tc.flags {
					t.Errorf("SuppressResponse sent %t, TimedRequest sent %t, want both %t", suppress, timed, tc.flags)
				}
				if want := uint64(tc.own.InteractionModelRevision()); tags[0xFF] != want {
					t.Errorf("InteractionModelRevision %d, want %d", tags[0xFF], want)
				}
			})
		})
	}
}

// statingInitiatorProvider is [resumeInitiatorProvider] with a peer that
// states params of itself, and of which the node knew known.
func statingInitiatorProvider(fab resumeFabric, sessions *operational.Manager, params, known *sessionparams.Parameters) CaseInitiatorProvider {
	return resumeInitiatorProviderWith(fab, sessions, func(c *operational.CASESession) { c.PeerParameters, c.KnownParameters = params, known })
}
