// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/udp"
)

// SetOpenListener sets [Config].OpenListener on a built bridge, for the
// external tests that build a bridge first and choose its socket after:
// false when b has started or takes TCP connections, whose listener
// shares the bound port.
func SetOpenListener(b *Bridge, open func() (*udp.Listener, error)) bool {
	if b == nil || open == nil || b.cfg.TCP.Incoming || b.startClaim.Load() {
		return false
	}
	b.cfg.OpenListener = open
	return true
}

// SkipRequiredPortCheck lets b start without its required ports, for the
// tests that drive a part of the bridge a port they do not attach never
// reaches ([skipRequiredPortCheck]).
func SkipRequiredPortCheck(b *Bridge) { skipRequiredPortCheck(b) }

// SessionSubject is the subject a fabric-filtered request on sessionID
// acts for ([Bridge.sessionSubject]), for the external tests that check
// what a host's session lookup gives the gates.
func SessionSubject(b *Bridge, sessionID datatype.SessionID) contract.Subject {
	return b.sessionSubject(sessionID, true)
}

// SetFailSafeCheckerForTest and SetFailSafeExpirerForTest replace the
// window's link to the fail-safe that its construction fixes
// ([CommissioningWindowConfig]), for the tests that swap it on one window.
func (w *CommissioningWindow) SetFailSafeCheckerForTest(c FailSafeChecker) {
	w.mu.Lock()
	w.failSafeChecker = c
	w.mu.Unlock()
}

func (w *CommissioningWindow) SetFailSafeExpirerForTest(e FailSafeExpirer) {
	w.mu.Lock()
	w.failSafeExpirer = e
	w.mu.Unlock()
}

// neverArmed is a [FailSafeChecker] that never reports an armed
// fail-safe, for the tests that do not exercise the window's guard.
type neverArmed struct{}

func (neverArmed) FailSafeArmed() bool { return false }

// MustCommissioningWindowForTest is [NewCommissioningWindow] for a test
// that cannot take its error: it panics on one.
func MustCommissioningWindowForTest(cfg CommissioningWindowConfig) *CommissioningWindow {
	w, err := NewCommissioningWindow(cfg)
	if err != nil {
		panic(err)
	}
	return w
}

// NewDisarmedWindowForTest is a window whose fail-safe is never armed,
// for the tests that do not exercise the guard.
func NewDisarmedWindowForTest() *CommissioningWindow {
	return MustCommissioningWindowForTest(CommissioningWindowConfig{FailSafeChecker: neverArmed{}})
}
