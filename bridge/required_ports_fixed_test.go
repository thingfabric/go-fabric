// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// missLookup is a session lookup that knows no session.
type missLookup struct{}

func (*missLookup) Lookup(datatype.SessionID) (*channel.Session, bool) { return nil, false }

func (*missLookup) SubjectFor(datatype.SessionID) (datatype.NodeID, []uint32, bool) {
	return 0, nil, false
}

func (*missLookup) FabricFor(datatype.SessionID) (datatype.FabricIndex, bool) { return 0, false }

func (*missLookup) IsPASE(datatype.SessionID) (pase, ok bool) { return false, false }

// TestRequiredPortsAreFixedOnceStarted pins owner decision C-O9 for the
// bridge's required ports: once Start has begun, each Attach of a required
// port — a replacement and a removal (nil) alike — returns
// ErrRequiredPortFixed and leaves the port Start checked in place.
func TestRequiredPortsAreFixedOnceStarted(t *testing.T) {
	t.Parallel()
	b, err := New(wbEmptySnapshotter, newFakeAdvertiser(), Config{Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	acl := endpoint.UnenforcedACL{}
	lookup := &missLookup{}
	reg := &fakeSessionRegistry{}
	tracker := mrp.NewAckTracker(mrp.DefaultStandaloneAckDelay)
	subs := subscription.NewManager(subscription.Config{}, nil)
	provider := NewPerExchangeCaseProvider(nil)
	for _, err := range []error{
		b.AttachACLLister(acl), b.AttachSessionLookup(lookup), b.AttachSessionRegistry(reg),
		b.AttachAckTracker(tracker), b.AttachSubscriptionManager(subs), b.AttachCaseHandlerProvider(provider),
	} {
		if err != nil {
			t.Fatalf("attach before Start: %v", err)
		}
	}
	if err := b.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = b.Stop(context.Background()) })

	unchanged := func() bool {
		b.mu.RLock()
		defer b.mu.RUnlock()
		return b.aclLister == endpoint.ACLLister(acl) && b.sessions == SessionLookup(lookup) &&
			b.sessionRegistry == SessionRegistry(reg) && b.ackTracker == tracker &&
			b.subManager == subs && b.caseProvider == CaseHandlerProvider(provider) &&
			b.registryCloseStop != nil && b.caseEvictStop != nil
	}
	attempts := []struct {
		name   string
		attach func() error
	}{
		{"ACLLister replaced", func() error { return b.AttachACLLister(endpoint.UnenforcedACL{}) }},
		{"ACLLister removed", func() error { return b.AttachACLLister(nil) }},
		{"SessionLookup replaced", func() error { return b.AttachSessionLookup(&missLookup{}) }},
		{"SessionLookup removed", func() error { return b.AttachSessionLookup(nil) }},
		{"SessionRegistry replaced", func() error { return b.AttachSessionRegistry(&fakeSessionRegistry{}) }},
		{"SessionRegistry removed", func() error { return b.AttachSessionRegistry(nil) }},
		{"AckTracker replaced", func() error { return b.AttachAckTracker(mrp.NewAckTracker(mrp.DefaultStandaloneAckDelay)) }},
		{"AckTracker removed", func() error { return b.AttachAckTracker(nil) }},
		{"SubscriptionManager replaced", func() error {
			return b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{}, nil))
		}},
		{"SubscriptionManager removed", func() error { return b.AttachSubscriptionManager(nil) }},
		{"CaseHandlerProvider replaced", func() error { return b.AttachCaseHandlerProvider(NewPerExchangeCaseProvider(nil)) }},
		{"CaseHandlerProvider removed", func() error { return b.AttachCaseHandlerProvider(nil) }},
	}
	for _, a := range attempts {
		if err := a.attach(); !errors.Is(err, ErrRequiredPortFixed) {
			t.Errorf("%s after Start = %v, want ErrRequiredPortFixed", a.name, err)
		}
		if !unchanged() {
			t.Fatalf("%s after Start changed the port", a.name)
		}
	}
}

// TestTypedNilPortIsNotAttached pins that a typed nil pointer passed as a
// port — (*store.Store)(nil), (*operational.Manager)(nil),
// (*PerExchangeCaseProvider)(nil) — is
// no port: the Attach does not call into it (it would panic) and Start
// names the port missing.
func TestTypedNilPortIsNotAttached(t *testing.T) {
	t.Parallel()
	b, err := New(wbEmptySnapshotter, newFakeAdvertiser(), Config{Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		b.AttachACLLister((*store.Store)(nil)),
		b.AttachSessionLookup((*missLookup)(nil)),
		b.AttachSessionRegistry((*operational.Manager)(nil)),
		b.AttachCaseHandlerProvider((*PerExchangeCaseProvider)(nil)),
	} {
		if err != nil {
			t.Fatalf("attach of a typed nil: %v", err)
		}
	}
	err = b.Start(context.Background())
	for _, want := range []error{ErrACLListerMissing, ErrSessionLookupMissing, ErrSessionRegistryMissing, ErrCaseHandlerProviderMissing} {
		if !errors.Is(err, want) {
			t.Errorf("Start = %v, lacks %v", err, want)
		}
	}
}
