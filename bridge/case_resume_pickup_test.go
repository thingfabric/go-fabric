// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestResumePickupFailureEndsTheAdapter: a resume whose session the host
// cannot install — its stake lost to another handshake, say — ends the
// adapter's handshake as a failed Sigma1 does: the adapter leaves its
// provider (the eviction hook runs) and returns the id it staked, instead
// of staying until the reaper takes it.
func TestResumePickupFailureEndsTheAdapter(t *testing.T) {
	t.Parallel()
	ipk := newCaseTestIPK(t)
	respID := newCaseTestIdentity(t, 0xBBBB, 1, ipk)
	sigma1Bytes, secret, rid := buildResumeSigma1(t)
	var released []uint16
	p := NewPerExchangeCaseProvider(func() *CaseAdapter {
		responder := sigma.ResponderConfig{
			SessionParameters: ownParameters(),
			Identity:          respID, Verifier: caseTestVerifier{}, SessionID: 0x2001,
			Resumption: &fakeResumptionStore{id: rid, secret: secret},
		}
		a := NewCaseAdapter(CaseConfig{Responder: responder})
		a.setOnEstablished(func(sigma.Established) error { return errors.New("stake lost") })
		a.setOnUnfinished(func(id datatype.SessionID) { released = append(released, uint16(id)) })
		return a
	})
	var evicted []HandshakeKey
	p.OnEvict(func(k HandshakeKey) { evicted = append(evicted, k) })
	k := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
	a, ok := p.Resolve(k).(*CaseAdapter)
	if !ok {
		t.Fatal("no adapter")
	}
	if _, err := a.ProcessSigma1(sigma1Bytes); err == nil {
		t.Fatal("the resume's pickup error did not come back")
	}
	if p.Active() != 0 || len(evicted) != 1 || evicted[0] != k {
		t.Fatalf("after a failed resume pickup: %d adapters, evictions %v; want the adapter gone and its eviction reported", p.Active(), evicted)
	}
	if len(released) != 1 || released[0] != 0x2001 {
		t.Fatalf("staked ids released %v, want [0x2001]", released)
	}
}

// TestResumePickupFailureKeepsALaterResume: two resumes overlap on one
// adapter — two unsecured datagrams of one initiator and exchange run on two
// goroutines — and the second installs its session while the host still
// refuses the first's. The first's failure ends its own step alone: the
// adapter stays with its provider, established under the second's session,
// whose staked id is not returned.
func TestResumePickupFailureKeepsALaterResume(t *testing.T) {
	t.Parallel()
	ipk := newCaseTestIPK(t)
	respID := newCaseTestIdentity(t, 0xBBBB, 1, ipk)
	first, secret1, rid1 := buildResumeSigma1(t)
	second, secret2, rid2 := buildResumeSigma1(t)
	var released, installed []datatype.SessionID
	p := NewPerExchangeCaseProvider(func() *CaseAdapter {
		responder := sigma.ResponderConfig{
			SessionParameters: ownParameters(),
			Identity:          respID, Verifier: caseTestVerifier{}, SessionID: 0x2001,
			RenewSessionID: func(prev datatype.SessionID) (datatype.SessionID, bool) { return prev + 1, true },
			Resumption:     resumeRecords{string(rid1): secret1, string(rid2): secret2},
		}
		a := NewCaseAdapter(CaseConfig{Responder: responder})
		a.setOnUnfinished(func(id datatype.SessionID) { released = append(released, id) })
		return a
	})
	k := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
	a, ok := p.Resolve(k).(*CaseAdapter)
	if !ok {
		t.Fatal("no adapter")
	}
	var refused datatype.SessionID
	a.setOnEstablished(func(est sigma.Established) error {
		if refused == 0 {
			refused = est.SessionID
			if op, _, err := replyParts(a.ProcessSigma1(second)); err != nil || op != mrp.SCOpcodeSigma2Resume {
				t.Errorf("the second resume: opcode %#x, err %v; want a Sigma2_Resume", op, err)
			}
			return errors.New("stake lost")
		}
		installed = append(installed, est.SessionID)
		return nil
	})
	if _, err := a.ProcessSigma1(first); err == nil {
		t.Fatal("the first resume's pickup error did not come back")
	}
	if len(installed) != 1 || installed[0] == refused {
		t.Fatalf("sessions installed %#x, refused %#x; want one other session", installed, refused)
	}
	if id, ok := a.establishedSession(); !ok || id != installed[0] {
		t.Errorf("the adapter names session %#x (%v), want the second resume's %#x", id, ok, installed[0])
	}
	if p.Active() != 1 {
		t.Errorf("%d adapters after the first resume failed, want the second resume's", p.Active())
	}
	if len(released) != 0 {
		t.Errorf("staked ids returned %#x while a session is established on the adapter, want none", released)
	}
}

// TestOverlappingResumesBothRefused: of two overlapping resumes the host
// refuses the first, then the second. The adapter goes back to what it was
// before either — not to the first's refused session — and ends.
func TestOverlappingResumesBothRefused(t *testing.T) {
	t.Parallel()
	ipk := newCaseTestIPK(t)
	first, secret1, rid1 := buildResumeSigma1(t)
	second, secret2, rid2 := buildResumeSigma1(t)
	responder := sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Identity:          newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001,
		RenewSessionID: func(prev datatype.SessionID) (datatype.SessionID, bool) { return prev + 1, true },
		Resumption:     resumeRecords{string(rid1): secret1, string(rid2): secret2},
	}
	p := NewPerExchangeCaseProvider(func() *CaseAdapter { return NewCaseAdapter(CaseConfig{Responder: responder}) })
	a, ok := p.Resolve(HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}).(*CaseAdapter)
	if !ok {
		t.Fatal("no adapter")
	}
	// The second resume runs on a goroutine of its own, held in its
	// callback until the first was refused.
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	calls := 0
	a.setOnEstablished(func(sigma.Established) error {
		calls++
		if calls == 1 {
			go func() { _, err := a.ProcessSigma1(second); done <- err }()
			<-entered
			return errors.New("stake lost")
		}
		close(entered)
		<-release
		return errors.New("table full")
	})
	if _, err := a.ProcessSigma1(first); err == nil {
		t.Error("the first resume's pickup error did not come back")
	}
	close(release)
	if err := <-done; err == nil {
		t.Error("the second resume's pickup error did not come back")
	}
	if id, ok := a.establishedSession(); ok || p.Active() != 0 {
		t.Errorf("after both were refused: session %#x (%v), %d adapters; want none", id, ok, p.Active())
	}
}

// TestResumeReplayDoesNotKeepARefusedResume: a second resume that announces
// the session id of the first — a replay, which installs nothing — is
// answered while the host still judges the first's session. The host refuses
// it, and the adapter ends: the replay established nothing that stays.
func TestResumeReplayDoesNotKeepARefusedResume(t *testing.T) {
	t.Parallel()
	ipk := newCaseTestIPK(t)
	first, secret1, rid1 := buildResumeSigma1(t)
	second, secret2, rid2 := buildResumeSigma1(t)
	responder := sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Identity:          newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{}, SessionID: 0x2001,
		RenewSessionID: func(prev datatype.SessionID) (datatype.SessionID, bool) { return prev, true },
		Resumption:     resumeRecords{string(rid1): secret1, string(rid2): secret2},
	}
	p := NewPerExchangeCaseProvider(func() *CaseAdapter { return NewCaseAdapter(CaseConfig{Responder: responder}) })
	a, ok := p.Resolve(HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}).(*CaseAdapter)
	if !ok {
		t.Fatal("no adapter")
	}
	calls := 0
	a.setOnEstablished(func(sigma.Established) error {
		calls++
		if op, _, err := replyParts(a.ProcessSigma1(second)); err != nil || op != mrp.SCOpcodeSigma2Resume {
			t.Errorf("the replay: opcode %#x, err %v; want a Sigma2_Resume", op, err)
		}
		return errors.New("stake lost")
	})
	if _, err := a.ProcessSigma1(first); err == nil {
		t.Error("the first resume's pickup error did not come back")
	}
	if calls != 1 {
		t.Fatalf("the host was asked %d times, want once", calls)
	}
	if id, ok := a.establishedSession(); ok || p.Active() != 0 {
		t.Errorf("after the refusal: session %#x (%v), %d adapters; want none", id, ok, p.Active())
	}
}
