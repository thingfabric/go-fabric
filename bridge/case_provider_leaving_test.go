// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"runtime"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// TestCaseProviderEndsAnAdapterOnce holds what each way out of the provider
// does with the adapter: its staked session id goes back once, and the
// eviction observers hear of it once — but not when the router ended the
// handshake, whose record is gone already. An observer finds the adapter no
// longer held and may use the provider.
func TestCaseProviderEndsAnAdapterOnce(t *testing.T) {
	t.Parallel()
	key := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
	for name, tc := range map[string]struct {
		end      func(p *PerExchangeCaseProvider, clk *clocktest.Fake, a *CaseAdapter)
		observed int
	}{
		"forgotten":             {func(p *PerExchangeCaseProvider, _ *clocktest.Fake, _ *CaseAdapter) { p.Forget(key) }, 1},
		"reset":                 {func(p *PerExchangeCaseProvider, _ *clocktest.Fake, _ *CaseAdapter) { p.Reset() }, 1},
		"failed":                {func(_ *PerExchangeCaseProvider, _ *clocktest.Fake, a *CaseAdapter) { a.handshakeFailed() }, 1},
		"ended by the router":   {func(_ *PerExchangeCaseProvider, _ *clocktest.Fake, a *CaseAdapter) { a.endHandshake(false) }, 0},
		"past its time to live": {func(p *PerExchangeCaseProvider, clk *clocktest.Fake, _ *CaseAdapter) { reapEvery(t, p, clk) }, 1},
		"the bound": {func(p *PerExchangeCaseProvider, clk *clocktest.Fake, _ *CaseAdapter) {
			for i := range maxCaseHandshakes {
				clk.Advance(time.Millisecond)
				p.Resolve(HandshakeKey{InitiatorNodeID: datatype.NodeID(0x2000 + i), ExchangeID: 1}).(*CaseAdapter).place.began()
			}
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			released := map[*CaseAdapter]int{}
			p := NewPerExchangeCaseProvider(func() *CaseAdapter {
				a := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionParameters: ownParameters(), SessionID: 0x2000}})
				a.setOnUnfinished(func(datatype.SessionID) { released[a]++ })
				return a
			})
			clk := clocktest.New(time.Unix(1_700_000_000, 0))
			p.SetClock(clk)
			a := p.Resolve(key).(*CaseAdapter)
			a.place.began()
			observed := 0
			p.OnEvict(func(k HandshakeKey) {
				if k != key {
					t.Errorf("%v evicted", k)
				}
				observed++
				if a.heldByProvider() {
					t.Error("an observer finds the evicted adapter held")
				}
				if p.Resolve(key) == CaseHandler(a) {
					t.Error("a Resolve after the end answers with the ended adapter")
				}
			})
			tc.end(p, clk, a)
			p.Forget(HandshakeKey{InitiatorNodeID: 0x9999, ExchangeID: 1}) // none of its own
			a.returnStake()                                                // idempotent
			if released[a] != 1 || observed != tc.observed {
				t.Errorf("staked id released %d times, %d evictions observed; want 1 and %d", released[a], observed, tc.observed)
			}
			if a.heldByProvider() {
				t.Error("the adapter is still held")
			}
		})
	}
}

// reapEvery runs p's reaper until it let an adapter go, 40 minutes of clk
// past the start: the last tick finds every adapter past its time to live.
func reapEvery(t *testing.T, p *PerExchangeCaseProvider, clk *clocktest.Fake) {
	t.Helper()
	gone := make(chan struct{})
	stop := p.OnEvict(func(HandshakeKey) { close(gone) })
	defer stop()
	p.StartReaper(t.Context(), time.Minute, 30*time.Minute)
	defer p.StopReaper()
	for clk.Pending() == 0 { // the reaper's ticker
		clk.Yield()
	}
	clk.Advance(40 * time.Minute)
	<-gone
}

// TestCaseProviderBoundSparesTheNewestAndTheUnbegun: the handshake that just
// began never loses the place it takes, also when others began at the same
// instant, and an adapter whose Sigma1 is still judged is none of the bound's.
func TestCaseProviderBoundSparesTheNewestAndTheUnbegun(t *testing.T) {
	t.Parallel()
	p := NewPerExchangeCaseProvider(func() *CaseAdapter { return NewCaseAdapter(CaseConfig{}) })
	p.SetClock(clocktest.New(time.Unix(1_700_000_000, 0))) // stands still: every age is the same
	judged := HandshakeKey{InitiatorNodeID: 1, ExchangeID: 1}
	waiting := p.Resolve(judged)
	for i := range 3 * maxCaseHandshakes {
		key := HandshakeKey{InitiatorNodeID: datatype.NodeID(0x1000 + i), ExchangeID: 1}
		a := p.Resolve(key).(*CaseAdapter)
		a.place.began()
		if p.Resolve(key) != CaseHandler(a) {
			t.Fatalf("handshake %d lost the place it just took", i)
		}
	}
	if p.Resolve(judged) != waiting {
		t.Error("an adapter that began nothing lost its place")
	}
	if got := p.Active(); got != maxCaseHandshakes+1 {
		t.Errorf("%d adapters held, want the bound and the one judged", got)
	}
}

// TestCaseProviderAgesFromTheBeginning: the time to live runs from the Sigma1
// that began the handshake; a later Resolve of the key does not extend it.
func TestCaseProviderAgesFromTheBeginning(t *testing.T) {
	t.Parallel()
	p := NewPerExchangeCaseProvider(func() *CaseAdapter { return NewCaseAdapter(CaseConfig{}) })
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	p.SetClock(clk)
	key := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
	a := p.Resolve(key).(*CaseAdapter)
	clk.Advance(40 * time.Second)
	a.place.began()
	clk.Advance(40 * time.Second)
	p.Resolve(key)
	p.reap(time.Minute)
	if p.Active() != 1 {
		t.Fatal("reaped 40 s after its handshake began")
	}
	clk.Advance(21 * time.Second)
	p.reap(time.Minute)
	if p.Active() != 0 {
		t.Fatal("kept 61 s after its handshake began, for a Resolve in between")
	}
}

// TestProvidersMakeAdaptersWithoutTheirLock: a factory may ask its provider. Of
// two messages of a handshake the first to enter its adapter keeps it, the
// other's gives its staked id back; one made before a Reset is not entered
// after it.
func TestProvidersMakeAdaptersWithoutTheirLock(t *testing.T) {
	t.Parallel()
	key := HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1}
	for name, during := range map[string]func(resolve, reset func()){
		"another message": func(resolve, _ func()) { resolve() },
		"a reset":         func(_, reset func()) { reset() },
	} {
		t.Run("CASE, "+name, func(t *testing.T) {
			t.Parallel()
			var p *PerExchangeCaseProvider
			made, released := 0, []datatype.SessionID{}
			p = NewPerExchangeCaseProvider(func() *CaseAdapter {
				made++
				id := datatype.SessionID(made)
				if made == 1 {
					during(func() { p.Resolve(key) }, p.Reset)
				}
				return NewCaseAdapter(CaseConfig{
					Responder:    sigma.ResponderConfig{SessionParameters: ownParameters(), SessionID: id},
					OnUnfinished: func(id datatype.SessionID) { released = append(released, id) },
				})
			})
			a := p.Resolve(key).(*CaseAdapter)
			if made != 2 || a.staked != 2 || !slices.Equal(released, []datatype.SessionID{1}) || !a.heldByProvider() {
				t.Errorf("%d made, the handshake's id %d, returned %v; want 2, 2, [1]", made, a.staked, released)
			}
		})
		t.Run("PASE, "+name, func(t *testing.T) {
			t.Parallel()
			var p *PerExchangePaseProvider
			made, released := 0, []datatype.SessionID{}
			p = NewPerExchangePaseProvider(func() *PaseAdapter {
				made++
				id := datatype.SessionID(made)
				if made == 1 {
					during(func() { p.Resolve(key) }, p.Reset)
				}
				return NewPaseAdapter(PaseConfig{SessionParameters: ownParameters(), SessionID: id, OnUnfinished: func(id datatype.SessionID) { released = append(released, id) }})
			})
			a := p.Resolve(key).(*PaseAdapter)
			if made != 2 || a.cfg.SessionID != 2 || !slices.Equal(released, []datatype.SessionID{1}) || p.Active() != 1 {
				t.Errorf("%d made, the pairing's id %d, returned %v; want 2, 2, [1]", made, a.cfg.SessionID, released)
			}
		})
	}
}

// TestCASEEndDuringASigma3Step: a Sigma3 whose handshake the router ends while
// the responder judges it establishes nothing, is not answered and leaves no
// shared secret behind; the end waits for none of it.
func TestCASEEndDuringASigma3Step(t *testing.T) {
	t.Parallel()
	a, s3, w := sigma3AdapterA7(t)
	var released []datatype.SessionID
	a.setOnUnfinished(func(id datatype.SessionID) { released = append(released, id) })
	a.setOnEstablished(func(sigma.Established) error {
		t.Error("the host was handed a session of the ended handshake")
		return nil
	})
	p := NewPerExchangeCaseProvider(func() *CaseAdapter { return a })
	p.Resolve(HandshakeKey{InitiatorNodeID: 0x1000, ExchangeID: 1})
	a.responder = endingCaseResponder{w, func() { a.endHandshake(false) }}
	res, err := a.step(caseAwaitSigma3, s3)
	if err != nil || res.outcome != stepOfEnded || res.reply.Opcode != 0 || res.session != 0 {
		t.Errorf("the step: %+v, %v; want nothing, stepOfEnded", res, err)
	}
	zeroedA7(t, w.built)
	if !slices.Equal(released, []datatype.SessionID{0x2001}) {
		t.Errorf("ids returned %v, want [0x2001] once", released)
	}
}

// endingCaseResponder ends the handshake once its Sigma3 was judged.
type endingCaseResponder struct {
	caseResponder
	end func()
}

func (r endingCaseResponder) ProcessSigma3(payload []byte) (*sigma.Established, error) {
	est, err := r.caseResponder.ProcessSigma3(payload)
	r.end()
	return est, err
}

// TestCASEStakeFollowsTheResponder: of two resumes on one adapter at once the
// second meets the responder after the first is noted, so the id to return to
// the host is the one the responder announced last.
func TestCASEStakeFollowsTheResponder(t *testing.T) {
	t.Parallel()
	first, secret1, rid1 := buildResumeSigma1(t)
	second, secret2, rid2 := buildResumeSigma1(t)
	a := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{
		SessionParameters: ownParameters(),
		Identity:          newCaseTestIdentity(t, 0xBBBB, 1, newCaseTestIPK(t)), Verifier: caseTestVerifier{}, SessionID: 0x2001,
		RenewSessionID: func(prev datatype.SessionID) (datatype.SessionID, bool) { return prev + 1, true },
		Resumption:     resumeRecords{string(rid1): secret1, string(rid2): secret2},
	}})
	done := make(chan stepResult, 1)
	r := &overtakenResponder{caseResponder: a.responder}
	r.during = func() {
		go func() {
			res, _ := a.step(caseAwaitSigma1, second)
			done <- res
		}()
		for range 200 { // the second overtakes, if it can
			runtime.Gosched()
		}
	}
	a.responder = r
	res1, err := a.step(caseAwaitSigma1, first)
	if err != nil {
		t.Fatal(err)
	}
	res2 := <-done
	if res1.session == 0 || res2.session <= res1.session || a.staked != res2.session {
		t.Errorf("sessions %#x, then %#x, staked %#x; want the second's", res1.session, res2.session, a.staked)
	}
}

// overtakenResponder runs during once its first Sigma1 was taken.
type overtakenResponder struct {
	caseResponder
	during func()
}

func (r *overtakenResponder) ProcessSigma1(payload []byte) (sigma.Sigma1ProcessResult, error) {
	res, err := r.caseResponder.ProcessSigma1(payload)
	if during := r.during; during != nil {
		r.during = nil
		during()
	}
	return res, err
}
