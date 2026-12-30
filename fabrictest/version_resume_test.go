// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// statedAt are the revisions a node at each version states in its session
// parameters: 1.6 as parity/schema.json has them at its head, 1.7 as
// connectedhomeip defines it (src/app/SpecificationDefinedRevisions.h:34,50,59
// at 043d5633).
var statedAt = map[surface.Version]sessionparams.Parameters{
	surface.Matter16: {InteractionModelRevision: 12, DataModelRevision: 21, SpecificationVersion: 0x01060100},
	surface.Matter17: {InteractionModelRevision: 14, DataModelRevision: 22, SpecificationVersion: 0x01070000},
}

// revisionsOf is p with its three revisions alone.
func revisionsOf(p sessionparams.Parameters) sessionparams.Parameters {
	return sessionparams.Parameters{InteractionModelRevision: p.InteractionModelRevision, DataModelRevision: p.DataModelRevision, SpecificationVersion: p.SpecificationVersion}
}

// caseAnswers are the Sigma2 and the parameters of the Sigma2_Resume messages
// the pair's device sent.
func (w *wireTap) caseAnswers(t *testing.T, p *fabrictest.Pair) (full int, resumed []sessionparams.Parameters) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, d := range w.datagrams {
		if a := p.Device.Addr(); !d.From.IP.Equal(a.IP) || d.From.Port != a.Port {
			continue
		}
		h, n, err := message.UnmarshalHeader(d.Payload)
		if err != nil || h.SessionID != 0 {
			continue
		}
		ph, m, err := message.UnmarshalProtocolHeader(d.Payload[n:])
		if err != nil || ph.ProtocolID != mrp.SecureChannelProtocolID {
			continue
		}
		if mrp.SCOpcode(ph.Opcode) == mrp.SCOpcodeSigma2 {
			full++
		}
		if mrp.SCOpcode(ph.Opcode) == mrp.SCOpcodeSigma2Resume {
			s, err := sigma.UnmarshalSigma2Resume(d.Payload[n+m:])
			if err != nil {
				t.Fatal(err)
			}
			if s.SessionParams == nil {
				t.Fatal("a Sigma2_Resume states no session parameters")
			}
			resumed = append(resumed, *s.SessionParams)
		}
	}
	return full, resumed
}

// TestResumptionStatesTheNewVersion: a node pairs, stops and starts at the
// other version over the same store, and the controller resumes. The node's
// Sigma2_Resume states the revisions of the version it runs at now, the
// controller's new session holds them in place of the record's, and its next
// request goes by them: a controller at 1.7 leaves its false flags out toward
// a node that became 1.7 and writes them again toward one that went back.
func TestResumptionStatesTheNewVersion(t *testing.T) {
	t.Parallel()
	for _, cv := range []surface.Version{surface.Matter16, surface.Matter17} {
		for _, way := range [][2]surface.Version{{surface.Matter16, surface.Matter17}, {surface.Matter17, surface.Matter16}} {
			t.Run("controller "+string(cv)+", node "+string(way[0])+" to "+string(way[1]), func(t *testing.T) {
				t.Parallel()
				ctx := testContext(t)
				version := way[0]
				site := fabrictest.NewSite(t, fabrictest.Options{Version: way[0]})
				p := site.CommissionedPair(fabrictest.PairOptions{
					// The node alone moves: an endpoint a host declares is
					// built at a version, and the host builds it anew.
					Device:     fabrictest.Topology{Configure: func(cfg *node.Config) { cfg.Surface.Version = version }},
					Controller: fabrictest.ControllerOptions{Version: cv},
				})
				for _, s := range fabrictestseam.PairOf(p).Peer().Sessions() {
					if got := revisionsOf(s.Parameters()); got != statedAt[way[0]] {
						t.Fatalf("the first session has the node at %+v, want %+v", got, statedAt[way[0]])
					}
				}

				tap := tapSite(site)
				version = way[1]
				if err := p.Device.Restart(ctx); err != nil {
					t.Fatal(err)
				}
				invokeUnknown(ctx, t, site, p)

				want := statedAt[way[1]]
				full, resumed := tap.caseAnswers(t, p)
				if full != 0 || len(resumed) == 0 {
					t.Fatalf("the node answered with %d Sigma2 and %d Sigma2_Resume, want a resumption alone", full, len(resumed))
				}
				for _, got := range resumed {
					if revisionsOf(got) != want {
						t.Errorf("the Sigma2_Resume states %+v, want the revisions %+v", got, want)
					}
				}
				live := 0
				for _, s := range fabrictestseam.PairOf(p).Peer().Sessions() {
					if s.IsClosing() {
						continue
					}
					live++
					if got := revisionsOf(s.Parameters()); !s.Resumed() || got != want {
						t.Errorf("the session is resumed: %t, with the node at %+v; want resumed with %+v", s.Resumed(), got, want)
					}
				}
				if live == 0 {
					t.Error("the controller has no session")
				}

				omitted := cv == surface.Matter17 && way[1] == surface.Matter17
				invokes := 0
				for _, m := range tap.messages(t, p) {
					if m.fromDevice || m.opcode != im.OpcodeInvokeRequest {
						continue
					}
					invokes++
					for _, tag := range falseFlagsOf(m.opcode) {
						if _, there := m.flags[tag]; there == omitted {
							t.Errorf("the request's flag %d is there: %t, want %t", tag, there, !omitted)
						}
					}
				}
				if invokes == 0 {
					t.Error("no request went out over the new session")
				}
			})
		}
	}
}

// invokeUnknown sends the node one command that its root does not serve: the
// request is what the test reads, and it changes nothing.
func invokeUnknown(ctx context.Context, t *testing.T, site *fabrictest.Site, p *fabrictest.Pair) {
	t.Helper()
	const root datatype.EndpointNumber = 0
	if err := site.Run(ctx, func(ctx context.Context) error {
		ia, err := fabrictestseam.PairOf(p).Connect(ctx)
		if err != nil {
			return err
		}
		_, _ = ia.Invoke(ctx, root, onoffdef.ToggleRequest{}, interaction.InvokeOptions{})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
