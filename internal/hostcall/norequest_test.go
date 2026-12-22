// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package hostcall_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/internal/hostcall"
)

// TestNoRequestSurvivesTheNotifySeam: the mark is read through Value, so
// a notify seam's WithoutCancel and a module's own value keep it.
func TestNoRequestSurvivesTheNotifySeam(t *testing.T) {
	t.Parallel()
	if !hostcall.IsNoRequest(hostcall.NoRequest()) {
		t.Fatal("NoRequest is not marked")
	}
	if !hostcall.IsNoRequest(context.WithoutCancel(hostcall.NoRequest())) {
		t.Error("WithoutCancel lost the mark")
	}
	if !hostcall.IsNoRequest(context.WithValue(hostcall.NoRequest(), moduleKey{}, 1)) {
		t.Error("a module value lost the mark")
	}
	if hostcall.IsNoRequest(context.Background()) || hostcall.IsNoRequest(nil) { //nolint:staticcheck // a nil ctx is answered too
		t.Error("an unmarked context reads as no request")
	}
}

// TestEnterKeepsTheBareNoRequest (Fable constraint 3): the module's own
// deferral of a change no request caused — a Quieter enters the ctx it
// captures — still reports "no request".
func TestEnterKeepsTheBareNoRequest(t *testing.T) {
	t.Parallel()
	for name, ctx := range map[string]context.Context{
		"bare":     hostcall.NoRequest(),
		"detached": context.WithoutCancel(hostcall.NoRequest()),
		// a notify seam, a listener and a timer capture each detach
		// (review #811, F2)
		"detached twice":  context.WithoutCancel(context.WithoutCancel(hostcall.NoRequest())),
		"detached thrice": context.WithoutCancel(context.WithoutCancel(context.WithoutCancel(hostcall.NoRequest()))),
	} {
		if !hostcall.IsNoRequest(hostcall.Enter(ctx)) {
			t.Errorf("%s: Enter masked the mark of the module's own no-request context", name)
		}
	}
}

// TestEnterMasksNoRequestOnAHostContext (Fable constraint 2): a context a
// host derived from an observer's NoRequest and hands to a setter is the
// host's call — the mark is masked, so the bridge's hook keeps the host's
// values instead of replacing them with the run's.
func TestEnterMasksNoRequestOnAHostContext(t *testing.T) {
	t.Parallel()
	derived := context.WithValue(context.WithoutCancel(hostcall.NoRequest()), hostKey{}, "surface")
	got := hostcall.Enter(derived)
	if hostcall.IsNoRequest(got) {
		t.Error("Enter kept the no-request mark on a host-derived context")
	}
	if v := got.Value(hostKey{}); v != "surface" {
		t.Errorf("host key: got %v, want surface", v)
	}
}

// TestEnterMasksNoRequestBelowTheDetaches: a host value anywhere in a
// chain of detaches makes the chain the host's — Enter masks the mark.
func TestEnterMasksNoRequestBelowTheDetaches(t *testing.T) {
	t.Parallel()
	derived := context.WithoutCancel(context.WithValue(context.WithoutCancel(hostcall.NoRequest()), hostKey{}, "surface"))
	if hostcall.IsNoRequest(hostcall.Enter(derived)) {
		t.Error("Enter kept the no-request mark on a detached host-derived context")
	}
	cancelled, cancel := context.WithCancel(hostcall.NoRequest())
	defer cancel()
	if hostcall.IsNoRequest(hostcall.Enter(context.WithoutCancel(cancelled))) {
		t.Error("Enter kept the no-request mark on a detached cancellable context")
	}
}
