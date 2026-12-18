// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package hostcall_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/hostcall"
)

type spanKey struct{}

// TestWithHostValuesKeepsTheModulesAuthority (concept v16 rule T2): a
// hostile host context — Background, cancelled, nil, one that puts its
// own value under a module key — neither cancels the module's work nor
// removes or shadows a module request value; the host's own values are
// answered, and the module's values the host does not know fall back.
func TestWithHostValuesKeepsTheModulesAuthority(t *testing.T) {
	t.Parallel()
	module, cancelModule := context.WithTimeout(context.Background(), time.Hour)
	defer cancelModule()
	module = context.WithValue(module, moduleKey{}, "subject")
	module = context.WithValue(module, hostKey{}, "surface")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	deadline, _ := module.Deadline()
	for name, host := range map[string]context.Context{
		"background": context.Background(),
		"cancelled":  context.WithValue(cancelled, spanKey{}, "span"),
		"shadowing":  context.WithValue(context.WithValue(module, moduleKey{}, "forged"), spanKey{}, "span"),
		"removing":   context.WithValue(context.WithValue(context.Background(), spanKey{}, "span"), moduleKey{}, nil),
		"nil":        nil,
	} {
		got := hostcall.WithHostValues(module, host)
		if v := got.Value(moduleKey{}); v != "subject" {
			t.Errorf("%s: module key = %v, want subject", name, v)
		}
		if v := got.Value(hostKey{}); v != "surface" {
			t.Errorf("%s: a module-side host value = %v, want surface (fallback)", name, v)
		}
		if got.Err() != nil {
			t.Errorf("%s: Err = %v; the host's cancellation leaked", name, got.Err())
		}
		if d, ok := got.Deadline(); !ok || !d.Equal(deadline) {
			t.Errorf("%s: Deadline = %v %v, want the module's %v", name, d, ok, deadline)
		}
		if got.Done() != module.Done() {
			t.Errorf("%s: Done is not the module's", name)
		}
		if host != nil && host.Value(spanKey{}) != nil && got.Value(spanKey{}) != "span" {
			t.Errorf("%s: the host's span = %v, want span", name, got.Value(spanKey{}))
		}
	}
	cancelModule()
	if got := hostcall.WithHostValues(module, context.Background()); got.Err() == nil {
		t.Error("the module's cancellation does not reach the wrapped context")
	}
}

// TestWithHostValuesNilModule: a nil module context is Background.
func TestWithHostValuesNilModule(t *testing.T) {
	t.Parallel()
	//nolint:staticcheck // SA1012: the nil module context is the case under test
	got := hostcall.WithHostValues(nil, context.WithValue(context.Background(), spanKey{}, "span"))
	if got.Value(spanKey{}) != "span" || got.Err() != nil {
		t.Errorf("nil module: span %v err %v", got.Value(spanKey{}), got.Err())
	}
	//nolint:staticcheck // SA1012: as above
	if got := hostcall.WithHostValues(nil, nil); got == nil {
		t.Error("nil module and host: got nil")
	}
}

// TestEnterSeesThroughHostValues: a span begun on an entered context
// leaves it entered — Enter returns it unchanged, the masked module value
// stays masked and the span stays — and one begun on NoRequest leaves it
// the module's own no-request context.
func TestEnterSeesThroughHostValues(t *testing.T) {
	t.Parallel()
	request := context.WithValue(context.Background(), moduleKey{}, "subject")
	entered := hostcall.Enter(request)
	span := func(ctx context.Context) context.Context {
		return hostcall.WithHostValues(ctx, context.WithValue(ctx, spanKey{}, "span"))
	}

	traced := span(entered)
	if got := hostcall.Enter(traced); got != traced {
		t.Error("Enter wrapped an entered context with a span again")
	}
	if v := traced.Value(moduleKey{}); v != nil {
		t.Errorf("masked module key through the span = %v, want nil", v)
	}
	nested := span(span(entered))
	if got := hostcall.Enter(nested); got != nested {
		t.Error("Enter wrapped an entered context with two spans again")
	}

	for name, ctx := range map[string]context.Context{
		"span":                span(hostcall.NoRequest()),
		"detached span":       context.WithoutCancel(span(hostcall.NoRequest())),
		"span over a detach":  span(context.WithoutCancel(hostcall.NoRequest())),
		"two spans, detached": context.WithoutCancel(span(context.WithoutCancel(span(hostcall.NoRequest())))),
	} {
		got := hostcall.Enter(ctx)
		if got != ctx {
			t.Errorf("%s: Enter wrapped the module's no-request context", name)
		}
		if !hostcall.IsNoRequest(got) {
			t.Errorf("%s: the no-request mark is lost", name)
		}
		if got.Value(spanKey{}) != "span" {
			t.Errorf("%s: the span is lost", name)
		}
	}

	// A host value over the span makes it the host's call: masked.
	derived := context.WithValue(span(hostcall.NoRequest()), hostKey{}, "surface")
	if hostcall.IsNoRequest(hostcall.Enter(derived)) {
		t.Error("Enter kept the no-request mark on a host-derived context over a span")
	}
	// A module value over the entry is not entered: Enter masks it.
	over := span(context.WithValue(entered, moduleKey{}, "commit"))
	if v := hostcall.Enter(over).Value(moduleKey{}); v != nil {
		t.Errorf("module value over the entry, through a span: %v, want masked", v)
	}
}
