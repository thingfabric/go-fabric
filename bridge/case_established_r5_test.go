// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// resumeRecords resumes every record it holds; each record's peer is
// another node than the full handshake's initiator.
type resumeRecords map[string][]byte

// ClaimResumptionID grants every claim.
func (resumeRecords) ClaimResumptionID([]byte) (func(), bool) { return func() {}, true }

func (s resumeRecords) GetByID(id []byte) (*sigma.ResumptionRecord, error) {
	secret, ok := s[string(id)]
	if !ok {
		return nil, errors.New("not found")
	}
	return &sigma.ResumptionRecord{
		SharedSecret: append([]byte(nil), secret...), ResumptionID: append([]byte(nil), id...),
		PeerNodeID: 0xC0FFEE, PeerCATs: []uint32{0x00010001},
	}, nil
}

// TestCaseEstablishedIsTheStepsOwnSession: another peer's valid resume
// Sigma1 is accepted on the same responder after the Sigma3 step and
// before the host has installed the Sigma3's session — on its own
// goroutine in production, from inside the callback here, the schedule
// the read-back of node/security.go left open. The session the callback
// receives is the Sigma3 handshake's: its keys, its peer's node id and
// session id, its session id; the resume's callback receives the
// resume's.
func TestCaseEstablishedIsTheStepsOwnSession(t *testing.T) {
	t.Parallel()
	ipk := newCaseTestIPK(t)
	initiator := newFixtureInitiator(t, newCaseTestIdentity(t, 0xAAAA, 1, ipk), caseTestVerifier{}, 0x1001)
	resumeSigma1, secret, rid := buildResumeSigma1(t)
	responder := sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Identity:          newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001,
		RenewSessionID: func(prev datatype.SessionID) (datatype.SessionID, bool) { return prev + 1, true },
		Resumption:     resumeRecords{string(rid): secret},
	}
	a := NewCaseAdapter(CaseConfig{Responder: responder})

	var got []sigma.Established
	a.setOnEstablished(func(est sigma.Established) error {
		if len(got) == 0 {
			got = append(got, sigma.Established{}) // the outer call's slot
			if op, _, err := replyParts(a.ProcessSigma1(resumeSigma1)); err != nil || op != mrp.SCOpcodeSigma2Resume {
				t.Fatalf("the interleaved resume: opcode %#x, err %v; want a Sigma2_Resume", op, err)
			}
			got[0] = est
			return nil
		}
		got = append(got, est)
		return nil
	})

	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	_, s2, err := replyParts(a.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	s3, err := initiator.ProcessSigma2Bytes(s2)
	if err != nil {
		t.Fatal(err)
	}
	taken, err := a.processSigma3(s3)
	if err != nil || taken.outcome != stepEstablished {
		t.Fatalf("Sigma3: outcome %d, err %v", taken.outcome, err)
	}
	res, ok := initiator.Result()
	if !ok {
		t.Fatal("the initiator did not finish")
	}
	if len(got) != 2 {
		t.Fatalf("%d sessions handed over, want 2 (the Sigma3's, the resume's)", len(got))
	}
	sigma3, resume := got[0], got[1]
	if sigma3.Keys != res.Keys {
		t.Error("the Sigma3's session does not carry its handshake's keys")
	}
	if sigma3.PeerNodeID != 0xAAAA || sigma3.PeerSessionID != 0x1001 || sigma3.SessionID != res.PeerSessionID || sigma3.SessionID != taken.session {
		t.Errorf("the Sigma3's session: peer node %#x, peer session %#x, session %#x; want 0xaaaa, 0x1001, %#x (the step's %#x)",
			sigma3.PeerNodeID, sigma3.PeerSessionID, sigma3.SessionID, res.PeerSessionID, taken.session)
	}
	if !sigma3.IdentityOK || sigma3.LocalNodeID != 0xBBBB || sigma3.Resume.Resumed || len(sigma3.PeerCATs) != 0 {
		t.Errorf("the Sigma3's session: identity %d/%#x (%v), resumed %v, CATs %v", sigma3.FabricIndex, sigma3.LocalNodeID, sigma3.IdentityOK, sigma3.Resume.Resumed, sigma3.PeerCATs)
	}
	if !bytes.Equal(sigma3.SharedSecret, res.SharedSecret) || !bytes.Equal(sigma3.ResumptionID, res.ResumptionID) {
		t.Error("the Sigma3's session does not carry its handshake's shared secret and resumption id")
	}
	if resume.PeerNodeID != 0xC0FFEE || len(resume.PeerCATs) != 1 || resume.PeerCATs[0] != 0x00010001 || !resume.Resume.Resumed || !bytes.Equal(resume.SharedSecret, secret) {
		t.Errorf("the resume's session: peer node %#x, CATs %v, resumed %v", resume.PeerNodeID, resume.PeerCATs, resume.Resume.Resumed)
	}
	if resume.SessionID == sigma3.SessionID {
		t.Errorf("the resume took the Sigma3's session id %#x", sigma3.SessionID)
	}
}

// TestResumeAwaitsItsOwnInstalledSession: two resumes on one adapter, the
// second accepted inside the first's established-callback and settled by
// the router between the first's step and the first's settlement — another
// goroutine's schedule, reproduced in line. Each awaits the initiator's
// Success for the session its own step installed.
func TestResumeAwaitsItsOwnInstalledSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		ipk := newCaseTestIPK(t)
		first, secret1, rid1 := buildResumeSigma1(t)
		second, secret2, rid2 := buildResumeSigma1(t)
		responder := sigma.ResponderConfig{
			SessionParameters: ownParameters(),
			Identity:          newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001,
			RenewSessionID: func(prev datatype.SessionID) (datatype.SessionID, bool) { return prev + 1, true },
			Resumption:     resumeRecords{string(rid1): secret1, string(rid2): secret2},
		}
		a := NewCaseAdapter(CaseConfig{Responder: responder})
		a.setOnCompletion(func(_ datatype.SessionID, completed bool) bool { return completed })

		hdr2, proto2 := r.request(mrp.SCOpcodeSigma1, 0x7002)
		var step2 stepResult
		var err2 error
		calls := 0
		a.setOnEstablished(func(sigma.Established) error {
			calls++
			if calls == 1 {
				step2, err2 = a.step(caseAwaitSigma1, second)
			}
			return nil
		})

		hdr1, proto1 := r.request(mrp.SCOpcodeSigma1, 0x7001)
		for i, key := range []HandshakeKey{handshakeKeyOf(hdr1, proto1.ExchangeID), handshakeKeyOf(hdr2, proto2.ExchangeID)} {
			r.b.markSigma1Replied(key, markOfHash([32]byte{byte(i + 1)}))
		}
		var step1 stepResult
		process1 := func(p []byte) (stepResult, error) {
			var err1 error
			step1, err1 = a.step(caseAwaitSigma1, p)
			// The second resume's goroutine settles before this one does.
			if err := r.b.handleCase(routeOf(r.peer.LocalAddr()), hdr2, proto2, nil, caseAwaitSigma1,
				func([]byte) (stepResult, error) { return step2, err2 }); err != nil {
				t.Errorf("handleCase (second): %v", err)
			}
			return step1, err1
		}
		if err := r.b.handleCase(routeOf(r.peer.LocalAddr()), hdr1, proto1, first, caseAwaitSigma1, process1); err != nil {
			t.Fatalf("handleCase (first): %v", err)
		}
		if step2.reply.Opcode != mrp.SCOpcodeSigma2Resume || err2 != nil {
			t.Fatalf("the second resume: opcode %#x, err %v", step2.reply.Opcode, err2)
		}
		id1, id2 := step1.session, step2.session
		if id1 == 0 || id2 == 0 || id1 == id2 {
			t.Fatalf("installed %#x, %#x; want two sessions", id1, id2)
		}
		for _, tc := range []struct {
			key  HandshakeKey
			want datatype.SessionID
		}{{handshakeKeyOf(hdr1, proto1.ExchangeID), id1}, {handshakeKeyOf(hdr2, proto2.ExchangeID), id2}} {
			if w := r.b.sc.resumeWaitOf(tc.key); w == nil || w.session != tc.want {
				t.Errorf("exchange %#x awaits %+v; want its own session %#x", tc.key.ExchangeID, w, tc.want)
			}
		}
	})
}

// TestSigma3WithoutStepValueIsNoEstablishment: a responder handed over already
// finished accepts the finishing Sigma3's retransmission
// ([sigma.ErrSigma3Retransmitted]) and builds no session value: the step sends
// no reply, so the router only acknowledges the message, as it did before the
// sentinel. With no established-callback installed the step must not report an
// established session (it named session 0 before) — it fails, the adapter does
// not read established afterwards, and it ends as a failed handshake ends: it
// leaves its provider and returns its staked id.
func TestSigma3WithoutStepValueIsNoEstablishment(t *testing.T) {
	t.Parallel()
	ipk := newCaseTestIPK(t)
	initiator := newFixtureInitiator(t, newCaseTestIdentity(t, 0xAAAA, 1, ipk), caseTestVerifier{}, 0x1001)
	a := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionParameters: ownParameters(), Identity: newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001}})
	s1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	_, s2, err := replyParts(a.ProcessSigma1(s1))
	if err != nil {
		t.Fatal(err)
	}
	s3, err := initiator.ProcessSigma2Bytes(s2)
	if err != nil {
		t.Fatal(err)
	}
	// The adapter does not see its responder finish; no callback installed.
	if est, err := a.responder.ProcessSigma3(s3); err != nil || est == nil {
		t.Fatalf("the finishing Sigma3: est %v, err %v", est, err)
	}

	// As a provider's adapter: the failed step leaves the provider and
	// returns the responder's id, once each.
	detached := 0
	var released []uint16
	p := NewPerExchangeCaseProvider(func() *CaseAdapter { return a })
	p.OnEvict(func(HandshakeKey) { detached++ })
	p.Resolve(HandshakeKey{InitiatorNodeID: 1, ExchangeID: 1})
	a.setOnUnfinished(func(id datatype.SessionID) { released = append(released, uint16(id)) })
	taken, err := a.processSigma3(s3)
	reply3 := taken.reply
	// The sentinel branch stands before the general error branch: behind
	// it, the retransmission would be answered with StatusReport(Failure).
	// The step sends no message at all — no StatusReport, neither Failure
	// nor a second Success.
	if reply3.Opcode == mrp.SCOpcodeStatusReport || len(reply3.Payload) != 0 {
		t.Fatalf("retransmitted Sigma3 answered with opcode %#x, payload % x; want no message (the sentinel is checked before the error branch)",
			uint8(reply3.Opcode), reply3.Payload)
	}
	op := uint8(reply3.Opcode)
	if !errors.Is(err, sigma.ErrSigma3Retransmitted) || taken.outcome != stepRefused || op != 0 || taken.session != 0 {
		t.Fatalf("retransmitted Sigma3 without a step value: opcode %#x, outcome %d, session %#x, err %v; want a failed step, no reply, ErrSigma3Retransmitted",
			op, taken.outcome, taken.session, err)
	}
	a.mu.RLock()
	established, id := a.stage == caseEstablished, a.session
	a.mu.RUnlock()
	if established || id != 0 {
		t.Fatalf("adapter reads established %v (session %#x) after a step without a value", established, id)
	}
	if detached != 1 || len(released) != 1 || released[0] != 0x2001 {
		t.Fatalf("the failed step: detached %d times, released %#x; want once each, the responder's id 0x2001",
			detached, released)
	}
}
