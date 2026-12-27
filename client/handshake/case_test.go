// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/route"
)

const (
	testFabricID datatype.FabricID = 0x0000_0000_0000_0F0B
	testNodeID   datatype.NodeID   = 0x0000_0000_0000_1234
)

// commissionedFabric starts a node, commissions it with the test
// commissioner and returns the node's address and our side of the fabric
// as controller node 112233, the identity the commissioner's ACL entry
// names.
func commissionedFabric(t *testing.T) (*net.UDPAddr, handshake.Fabric) {
	t.Helper()
	return commissionedFabricWithDeviceCATs(t, nil)
}

// commissionedFabricWithDeviceCATs commissions a node whose NOC carries
// deviceCATs — matter.js CaseSessionCatsTest.ts commissionedPair's
// deviceCats at 2fc8945be.
func commissionedFabricWithDeviceCATs(t *testing.T, deviceCATs []uint32) (*net.UDPAddr, handshake.Fabric) {
	t.Helper()
	_, addr, fabric := commissionedNode(t, deviceCATs)
	return addr, fabric
}

// commissionedNode is [commissionedFabricWithDeviceCATs] that also returns
// the node with its site, for a test that waits for the responder's record
// ([awaitNodeRecord]).
func commissionedNode(t *testing.T, deviceCATs []uint32) (onSite, *net.UDPAddr, handshake.Fabric) {
	t.Helper()
	site, n, addr := startNodeOnSite(t)
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), bridgetest.Options{
		Passcode: testPasscode, Discriminator: 3840, FabricID: testFabricID, NodeID: testNodeID, Seed: 7,
		DeviceCAT: deviceCATs,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := c.Commission(ctx)
	if err != nil {
		t.Fatalf("Commission: %v", err)
	}
	s.Close()
	id := c.ControllerIdentity(bridgetest.DefaultControllerNodeID)
	id.FabricIndex = 1
	verifier, err := mattercert.NewVerifier(c.RootPublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return onSite{site: site, n: n}, addr, handshake.Fabric{Identity: &id, RootPublicKey: c.RootPublicKey(), Verifier: verifier}
}

// awaitNodeRecord waits until n holds the resumption record with id. The
// initiator saves its record before CASE returns, the responder after the
// establishment — in matter.js only after the Success's acknowledgement
// wait (CaseServer.ts:341, :366-367 at 2fc8945be), while the initiator waits
// for nothing after the Success (CaseClient.ts:336-384) — so a test that
// resumes right away waits for the node's record first (#578).
func awaitNodeRecord(t *testing.T, n onSite, id []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := n.site.Eventually(ctx, "the node's resumption record", func() bool {
		_, err := n.n.Store().GetResumptionByID(ctx, id)
		return err == nil
	}); err != nil {
		held, herr := n.n.Store().GetResumptionByPeer(context.Background(), 1, bridgetest.DefaultControllerNodeID)
		t.Fatalf("%v: want the id %x, the node holds %x for the peer (%v)", err, id, held.ResumptionID, herr)
	}
}

// onSite is a node with the site it runs on.
type onSite struct {
	site *fabrictest.Site
	n    *node.Node
}

// TestCASEAndResumption: a full CASE handshake with a commissioned node,
// then a second one that resumes from the record the first saved; both
// sessions carry IM traffic.
func TestCASEAndResumption(t *testing.T) {
	t.Parallel()
	n, addr, fabric := commissionedNode(t, nil)
	m, rec := newManager(t)
	store := &handshake.MemoryResumptionStore{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// The exchange options reach the Sigma exchange (CASEOptions.Exchange,
	// OnExchange): the connection process's notifiers.
	var sends, receipts atomic.Int32
	var opened atomic.Pointer[exchange.Exchange]
	s, resumed, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{
		Resumption: store,
		Exchange: exchange.Options{
			OnSend:    func(int) { sends.Add(1) },
			OnReceive: func(*exchange.Message, bool) { receipts.Add(1) },
		},
		OnExchange: opened.Store,
	})
	if err != nil {
		t.Fatalf("CASE: %v", err)
	}
	if opened.Load() == nil || sends.Load() < 2 || receipts.Load() < 2 {
		t.Fatalf("exchange options: opened %v, %d sends, %d receipts", opened.Load() != nil, sends.Load(), receipts.Load())
	}
	if resumed || s.Resumed() || s.PeerNodeID() != testNodeID || s.NodeID() != bridgetest.DefaultControllerNodeID {
		t.Fatalf("session resumed=%v peer 0x%X local %d", resumed, s.PeerNodeID(), s.NodeID())
	}
	if r := s.ReportedParameters(); r == nil || r.MaxPathsPerInvoke == 0 {
		t.Fatalf("Sigma2 session parameters not reported: %+v", r)
	}
	readNodeLabel(t, m, s)
	record, ok, _ := store.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID})
	if !ok || len(record.ResumptionID) != 16 || len(record.SharedSecret) == 0 || record.SessionParameters.SessionIdleInterval == 0 {
		t.Fatalf("resumption record %+v (%v)", record, ok)
	}
	awaitNodeRecord(t, n, record.ResumptionID)

	s2, resumed, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{Resumption: store})
	if err != nil {
		t.Fatalf("second CASE: %v", err)
	}
	if !resumed || !s2.Resumed() || s2.ID() == s.ID() {
		t.Fatalf("second CASE resumed=%v id %d (first %d)", resumed, s2.ID(), s.ID())
	}
	readNodeLabel(t, m, s2)
	again, _, _ := store.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID})
	if bytes.Equal(again.ResumptionID, record.ResumptionID) || !bytes.Equal(again.SharedSecret, record.SharedSecret) {
		t.Fatal("the resumed handshake did not move the record to the new resumption id")
	}
	if n := invalidParams(rec.unsecuredStatusReports()); n != 0 {
		t.Fatalf("%d InvalidParam reports on success", n)
	}
	m.CloseSession(ctx, s)
	m.CloseSession(ctx, s2)
}

// TestCASEStaleRecordFallsBackToFullHandshake: a record the node does not
// know makes it answer Sigma2; the new record replaces the stale one, and
// the session and the record take the peer's CATs from its NOC, not the
// stale record's — then a resumption carries the same CATs. Ports matter.js
// CaseSessionCatsTest.ts "replaces the CATs of a rejected resumption with
// the peer's CATs in full CASE" (CaseSessionCatsTest.ts:150-181), "uses the
// peer's CATs on a session we initiate with full CASE"
// (CaseSessionCatsTest.ts:101-123) and "… with resumption"
// (CaseSessionCatsTest.ts:125-148), with and without CATs in the device NOC,
// at 2fc8945be (CaseClient.ts:355-366).
func TestCASEStaleRecordFallsBackToFullHandshake(t *testing.T) {
	t.Parallel()
	for _, deviceCATs := range [][]uint32{{0x0002_0001}, nil} {
		t.Run(fmt.Sprintf("device CATs %v", deviceCATs), func(t *testing.T) {
			t.Parallel()
			n, addr, fabric := commissionedNode(t, deviceCATs)
			m, _ := newManager(t)
			store := &handshake.MemoryResumptionStore{}
			stale := handshake.ResumptionRecord{
				Peer:                  exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID},
				SharedSecret:          make([]byte, 32),
				ResumptionID:          make([]byte, 16),
				CaseAuthenticatedTags: []uint32{0x0003_0001}, // STALE_CAT
			}
			if err := store.SaveResumptionRecord(context.Background(), stale); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			s, resumed, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{Resumption: store})
			if err != nil {
				t.Fatalf("CASE: %v", err)
			}
			if resumed {
				t.Fatal("resumed from a record the node never issued")
			}
			if cats := s.CaseAuthenticatedTags(); !slices.Equal(cats, deviceCATs) {
				t.Fatalf("session CATs %v, want the peer's NOC's %v", cats, deviceCATs)
			}
			rec, _, _ := store.FindResumptionRecord(context.Background(), stale.Peer)
			if bytes.Equal(rec.ResumptionID, stale.ResumptionID) {
				t.Fatal("the stale record was not replaced")
			}
			if !slices.Equal(rec.CaseAuthenticatedTags, deviceCATs) {
				t.Fatalf("record CATs %v, want the peer's NOC's %v", rec.CaseAuthenticatedTags, deviceCATs)
			}
			readNodeLabel(t, m, s)
			awaitNodeRecord(t, n, rec.ResumptionID)
			s2, resumed, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{Resumption: store})
			if err != nil {
				t.Fatalf("second CASE: %v", err)
			}
			if !resumed {
				t.Fatal("the second handshake did not resume")
			}
			if cats := s2.CaseAuthenticatedTags(); !slices.Equal(cats, deviceCATs) {
				t.Fatalf("resumed session CATs %v, want the peer's NOC's %v", cats, deviceCATs)
			}
			m.CloseSession(ctx, s)
			m.CloseSession(ctx, s2)
		})
	}
}

// TestCASEUnknownDestination: Sigma1 for a node id the node is not makes
// it answer with a StatusReport error, which is transient — the peer
// reported the failure itself, so no InvalidParam goes back (causedBy
// TransientPeerCommunicationError, CaseClient.ts:88-92).
func TestCASEUnknownDestination(t *testing.T) {
	t.Parallel()
	addr, fabric := commissionedFabric(t)
	m, rec := newManager(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID+1, handshake.CASEOptions{})
	var se *exchange.StatusReportError
	if !errors.As(err, &se) || !errors.Is(err, exchange.ErrTransient) {
		t.Fatalf("CASE to an unknown node = %v, want a StatusReportError", err)
	}
	if n := invalidParams(rec.unsecuredStatusReports()); n != 0 {
		t.Fatalf("%d InvalidParam reports sent, want none", n)
	}
}

// TestCASEPeerChainDoesNotVerify: a responder NOC that does not chain to
// the root we verify against fails the handshake after Sigma2
// (CaseClient.ts:314, fabric.verifyCredentials); that is data the peer
// sent, so InvalidParam goes back (CaseClient.ts:83-99).
func TestCASEPeerChainDoesNotVerify(t *testing.T) {
	t.Parallel()
	addr, fabric := commissionedFabric(t)
	m, rec := newManager(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	other := bridgetest.Dial(t, addr.String(), bridgetest.Options{Passcode: testPasscode, FabricID: testFabricID, NodeID: testNodeID, Seed: 99})
	wrongRoot, err := mattercert.NewVerifier(other.RootPublicKey())
	if err != nil {
		t.Fatal(err)
	}
	fabric.Verifier = wrongRoot
	_, _, err = handshake.CASE(ctx, m, route.FromUDPAddr(addr), fabric, testNodeID, handshake.CASEOptions{})
	if !errors.Is(err, sigma.ErrSignatureInvalid) || errors.Is(err, exchange.ErrTransient) {
		t.Fatalf("CASE with a verifier of another root = %v, want sigma.ErrSignatureInvalid", err)
	}
	if n := invalidParams(rec.unsecuredStatusReports()); n != 1 {
		t.Fatalf("%d InvalidParam reports sent, want 1", n)
	}
	if _, _, err := handshake.CASE(ctx, m, route.FromUDPAddr(addr), handshake.Fabric{}, testNodeID, handshake.CASEOptions{}); err == nil {
		t.Fatal("CASE without an identity accepted")
	}
}
