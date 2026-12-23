// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
)

// fakeAcceptorSource records what it is asked for and hands out acceptors that
// record what becomes of them.
type fakeAcceptorSource struct {
	asked []bridge.WindowOpening
	made  []*fakeAcceptor
	err   error
}

func (f *fakeAcceptorSource) PaseAcceptor(opening bridge.WindowOpening) (bridge.PaseAcceptor, error) {
	f.asked = append(f.asked, opening)
	if f.err != nil {
		return nil, f.err
	}
	a := &fakeAcceptor{}
	f.made = append(f.made, a)
	return a, nil
}

type fakeAcceptor struct {
	window uint64
	closes int
}

func (*fakeAcceptor) Resolve(bridge.HandshakeKey) bridge.PaseHandler { return nil }

func (a *fakeAcceptor) Opened(generation uint64) { a.window = generation }

func (a *fakeAcceptor) Close() { a.closes++ }

// newTestVerifier returns a dummy 97-byte Matter PAKE passcode verifier
// (w0 || L per Matter §3.10.5). CommissioningWindow.OpenWindow does not
// length-validate the verifier itself — that is its acceptor source's job — so any non-empty byte slice exercises the wiring
// path under test here.
func newTestVerifier() []byte {
	return bytes.Repeat([]byte{0x42}, 97)
}

func newTestSalt() []byte {
	return bytes.Repeat([]byte{0x07}, 16)
}

// TestWindowAsksForItsAcceptor: the source makes the acceptor of every window
// — of the administrator's with the verifier it supplied, taken over as it is
// — and the acceptor learns its window and is closed once, when that window
// closed or another took its place.
func TestWindowAsksForItsAcceptor(t *testing.T) {
	t.Parallel()
	w := bridge.NewDisarmedWindowForTest()
	src := &fakeAcceptorSource{}
	w.SetPaseAcceptorSource(src)
	enhanced := core.OpenWindowParams{CommissioningTimeoutSeconds: 600, PAKEPasscodeVerifier: newTestVerifier(), Iterations: 1000, Salt: newTestSalt()}
	basic := enhanced
	basic.IsBasicWindow = true
	for i, step := range []struct {
		open     func() error
		own      bool
		supplied bool
	}{
		{func() error { return w.OpenOwnWindow(t.Context(), 0) }, true, false},
		{func() error { return w.OpenOwnWindow(t.Context(), 0) }, true, false}, // a restart
		{func() error { return w.OpenWindow(t.Context(), enhanced) }, false, true},
		{func() error { w.CloseFor(bridge.WindowClosedByHost); return w.OpenWindow(t.Context(), basic) }, false, false},
	} {
		if err := step.open(); err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		if len(src.asked) != i+1 {
			t.Fatalf("open %d: the source was asked %d times", i, len(src.asked))
		}
		asked := src.asked[i]
		if asked.Own != step.own || (asked.Verifier != nil) != step.supplied {
			t.Errorf("open %d: asked for %+v", i, asked)
		}
		if v := asked.Verifier; v != nil && (!bytes.Equal(v.Value, enhanced.PAKEPasscodeVerifier) || v.Iterations != enhanced.Iterations || !bytes.Equal(v.Salt, enhanced.Salt)) {
			t.Errorf("open %d: verifier %+v, want the administrator's", i, v)
		}
		if got, want := src.made[i].window, w.Snapshot().Generation; got != want {
			t.Errorf("open %d: the acceptor was told window %d, want %d", i, got, want)
		}
		for j, a := range src.made {
			want := 1
			if j == i {
				want = 0
			}
			if a.closes != want {
				t.Errorf("open %d: acceptor %d closed %d times, want %d", i, j, a.closes, want)
			}
		}
	}
	if err := w.RevokeWindow(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := src.made[3].closes; got != 1 {
		t.Errorf("the revoked window's acceptor closed %d times, want once", got)
	}
}

// TestRefusedAcceptorLeavesTheOpenWindow: a verifier the source refuses opens
// no window and changes nothing of the one that is open: the node's own stays,
// its acceptor with it, and nobody is told anything.
func TestRefusedAcceptorLeavesTheOpenWindow(t *testing.T) {
	t.Parallel()
	w := bridge.NewDisarmedWindowForTest()
	src := &fakeAcceptorSource{}
	w.SetPaseAcceptorSource(src)
	if err := w.OpenOwnWindow(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	before, told := w.Snapshot(), 0
	w.OnTransition(func(bridge.WindowState) { told++ })
	src.err = errors.New("malformed verifier")
	err := w.OpenWindow(t.Context(), core.OpenWindowParams{CommissioningTimeoutSeconds: 600, PAKEPasscodeVerifier: newTestVerifier(), Iterations: 1000, Salt: newTestSalt()})
	if !errors.Is(err, src.err) {
		t.Errorf("OpenWindow = %v, want the source's error", err)
	}
	if after := w.Snapshot(); after != before || told != 0 || src.made[0].closes != 0 {
		t.Errorf("window %+v, told %d times, acceptor closed %d times; want %+v, untouched", after, told, src.made[0].closes, before)
	}
}

// TestEnhancedWindowIsNotJointFabricUnlessAsked holds which window reports
// IsJointFabric (the CM=3 advertisement) (R2-P6-wire-0808): an enhanced
// window with a verifier is joint only when the opener asks for it, and a
// basic window never is, asked or not.
func TestEnhancedWindowIsNotJointFabricUnlessAsked(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		basic bool
		joint bool
		want  bool
	}{
		{name: "enhanced, not asked", joint: false, want: false},
		{name: "enhanced, asked", joint: true, want: true},
		{name: "basic, asked", basic: true, joint: true, want: false},
		{name: "basic, not asked", basic: true, joint: false, want: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := bridge.NewDisarmedWindowForTest()
			p := core.OpenWindowParams{CommissioningTimeoutSeconds: 600, IsBasicWindow: c.basic, JointFabric: c.joint}
			if !c.basic {
				p.PAKEPasscodeVerifier, p.Iterations, p.Salt = newTestVerifier(), 1000, newTestSalt()
			}
			if err := w.OpenWindow(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			if got := w.IsJointFabric(); got != c.want {
				t.Fatalf("IsJointFabric() = %v, want %v", got, c.want)
			}
		})
	}
}
