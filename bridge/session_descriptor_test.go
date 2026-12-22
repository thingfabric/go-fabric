// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
)

// entryDescriptor is the descriptor of an operational entry, as the node
// facade's resolver answers it: one read of the entry's fabric, the rest
// fixed when the entry and its session were built.
func entryDescriptor(e *operational.Entry) SessionDescriptor {
	mode := datatype.AuthModeCASE
	if e.IsPASE() {
		mode = datatype.AuthModePASE
	}
	return SessionDescriptor{
		AuthMode:    mode,
		Fabric:      e.FabricIndex(),
		PeerNodeID:  e.Session().PeerNodeID(),
		PeerCATs:    e.Session().PeerCATs(),
		LocalNodeID: e.Session().LocalNodeID(),
	}
}

// localNodeOf is the local node id of the session l holds for id, 0 when
// it holds none: what a test lookup's descriptor names as LocalNodeID.
func localNodeOf(l SessionLookup, id datatype.SessionID) datatype.NodeID {
	if s, ok := l.Lookup(id); ok && s != nil {
		return s.LocalNodeID()
	}
	return 0
}

// countingDescriber answers one descriptor for one session and counts
// every port call the bridge makes on it.
type countingDescriber struct {
	id        datatype.SessionID
	d         SessionDescriptor
	known     bool
	describes atomic.Int32
	lookups   atomic.Int32
}

func (c *countingDescriber) Lookup(datatype.SessionID) (*channel.Session, bool) {
	c.lookups.Add(1)
	return nil, false
}

func (c *countingDescriber) DescriptorFor(id datatype.SessionID) (SessionDescriptor, bool) {
	c.describes.Add(1)
	if id != c.id || !c.known {
		return SessionDescriptor{}, false
	}
	return c.d, true
}

// TestSessionSubjectReadsTheDescriptorOnce pins #719: the subject of a
// request is built from one DescriptorFor call — no further read of the
// session, not even its Lookup — so it is one state the session had.
func TestSessionSubjectReadsTheDescriptorOnce(t *testing.T) {
	t.Parallel()
	for name, d := range map[string]SessionDescriptor{
		"CASE":               {AuthMode: datatype.AuthModeCASE, Fabric: 1, PeerNodeID: 0x1111, PeerCATs: []uint32{0x0001_0001}, LocalNodeID: 0x2222},
		"PASE before AddNOC": {AuthMode: datatype.AuthModePASE},
		"PASE adopted":       {AuthMode: datatype.AuthModePASE, Fabric: 3, LocalNodeID: 0x3333},
		"CASE without node":  {AuthMode: datatype.AuthModeCASE, Fabric: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &countingDescriber{id: 9, d: d, known: true}
			b := newACLTestBridge(t, &aclStoreFake{})
			b.mu.Lock()
			b.sessions = c
			b.mu.Unlock()
			_ = b.sessionSubject(9, true)
			if n := c.describes.Load(); n != 1 {
				t.Errorf("DescriptorFor called %d times, want 1", n)
			}
			if n := c.lookups.Load(); n != 0 {
				t.Errorf("Lookup called %d times, want 0", n)
			}
		})
	}
	t.Run("session 0 reads nothing", func(t *testing.T) {
		t.Parallel()
		c := &countingDescriber{id: 0, known: true, d: SessionDescriptor{AuthMode: datatype.AuthModePASE}}
		b := newACLTestBridge(t, &aclStoreFake{})
		b.mu.Lock()
		b.sessions = c
		b.mu.Unlock()
		if s := b.sessionSubject(0, false); s.AuthMode != datatype.AuthModeNone {
			t.Errorf("sessionSubject(0) = %+v, want the zero subject", s)
		}
		if n := c.describes.Load() + c.lookups.Load(); n != 0 {
			t.Errorf("session 0 made %d port calls, want 0", n)
		}
	})
}

// TestSessionSubjectFromTheDescriptor pins the branches of sessionSubject
// on one descriptor: every one that is not a PASE or a CASE subject the
// gates can judge is the zero subject (fail-closed), and the subjects it
// does build carry the descriptor's parts as they are.
func TestSessionSubjectFromTheDescriptor(t *testing.T) {
	t.Parallel()
	zero := contract.Subject{}
	for _, c := range []struct {
		name  string
		d     SessionDescriptor
		known bool
		want  contract.Subject
	}{
		{"an unknown session", SessionDescriptor{AuthMode: datatype.AuthModePASE}, false, zero},
		{"no auth mode", SessionDescriptor{Fabric: 1, PeerNodeID: 0x1111}, true, zero},
		{"a group auth mode", SessionDescriptor{AuthMode: datatype.AuthModeGroup, Fabric: 1, PeerNodeID: 0x1111}, true, zero},
		{"an internal auth mode", SessionDescriptor{AuthMode: datatype.AuthModeInternal, Fabric: 1, PeerNodeID: 0x1111}, true, zero},
		{"PASE on the unresolvable fabric", SessionDescriptor{AuthMode: datatype.AuthModePASE, Fabric: endpointpkg.FabricIndexUnresolvable}, true, zero},
		{"CASE on the unresolvable fabric", SessionDescriptor{AuthMode: datatype.AuthModeCASE, Fabric: endpointpkg.FabricIndexUnresolvable, PeerNodeID: 0x1111}, true, zero},
		{"CASE without a fabric", SessionDescriptor{AuthMode: datatype.AuthModeCASE, PeerNodeID: 0x1111}, true, zero},
		{"CASE without a peer node", SessionDescriptor{AuthMode: datatype.AuthModeCASE, Fabric: 1}, true, zero},
		{
			"PASE before AddNOC",
			SessionDescriptor{AuthMode: datatype.AuthModePASE, LocalNodeID: 0x9999},
			true,
			contract.Subject{AuthMode: datatype.AuthModePASE, FabricFiltered: true},
		},
		{
			"PASE adopted onto a fabric",
			SessionDescriptor{AuthMode: datatype.AuthModePASE, Fabric: 3, LocalNodeID: 0x3333},
			true,
			contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 3, LocalNodeID: 0x3333, FabricFiltered: true},
		},
		{
			"CASE",
			SessionDescriptor{AuthMode: datatype.AuthModeCASE, Fabric: 1, PeerNodeID: 0x1111, PeerCATs: []uint32{0x0001_0001}, LocalNodeID: 0x2222},
			true,
			contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, CATs: []uint32{0x0001_0001}, LocalNodeID: 0x2222, FabricFiltered: true},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := newACLTestBridge(t, &aclStoreFake{})
			b.mu.Lock()
			b.sessions = &countingDescriber{id: 9, d: c.d, known: c.known}
			b.mu.Unlock()
			got := b.sessionSubject(9, true)
			if got.AuthMode != c.want.AuthMode || got.Fabric != c.want.Fabric || got.NodeID != c.want.NodeID ||
				!slices.Equal(got.CATs, c.want.CATs) || got.LocalNodeID != c.want.LocalNodeID || got.FabricFiltered != c.want.FabricFiltered {
				t.Errorf("sessionSubject = %+v, want %+v", got, c.want)
			}
		})
	}
}

// TestSessionSubjectWithoutAWiredResolver: an adapter not built by its
// constructor (the zero value) describes nothing, and every session on it
// has the zero subject — fail-closed (Start refuses it besides,
// ErrSessionDescriptorResolverMissing).
func TestSessionSubjectWithoutAWiredResolver(t *testing.T) {
	t.Parallel()
	b := newACLTestBridge(t, &aclStoreFake{})
	b.mu.Lock()
	b.sessions = &OperationalSessionLookup{}
	b.mu.Unlock()
	if s := b.sessionSubject(9, false); s.AuthMode != datatype.AuthModeNone {
		t.Errorf("sessionSubject on an unwired adapter = %+v, want the zero subject", s)
	}
	if f := b.resolveSessionFabric(9); f != endpointpkg.FabricIndexUnresolvable {
		t.Errorf("resolveSessionFabric on an unwired adapter = %d, want FabricIndexUnresolvable", f)
	}
}

// TestSessionDescriptorOfAnAdoptedPASEEntry: an operational PASE entry
// that AddNOC adopted onto a fabric is described as PASE on that fabric,
// in one read — the mode survives the adoption, as chip's AdoptFabricIndex
// changes the fabric index alone.
func TestSessionDescriptorOfAnAdoptedPASEEntry(t *testing.T) {
	t.Parallel()
	mgr := operational.NewManager(nil)
	secret := make([]byte, 16)
	for i := range secret {
		secret[i] = byte(i + 3)
	}
	e, err := openPaseFresh(mgr, 1, 2, 0, secret)
	if err != nil {
		t.Fatal(err)
	}
	if d := entryDescriptor(e); d.AuthMode != datatype.AuthModePASE || d.Fabric != 0 {
		t.Fatalf("before AddNOC: %+v, want PASE without a fabric", d)
	}
	if err := mgr.AdoptFabricIndex(e.SessionID(), 2); err != nil {
		t.Fatal(err)
	}
	if d := entryDescriptor(e); d.AuthMode != datatype.AuthModePASE || d.Fabric != 2 {
		t.Fatalf("after AddNOC: %+v, want PASE on fabric 2", d)
	}
}

// noSession is a session getter that knows no session.
func noSession(datatype.SessionID) (*channel.Session, bool) { return nil, false }

// noDescriptor is a descriptor resolver that describes no session.
func noDescriptor(datatype.SessionID) (SessionDescriptor, bool) { return SessionDescriptor{}, false }

// mustSessionLookup is [NewOperationalSessionLookup] that fails tb on an
// error.
func mustSessionLookup(tb testing.TB, get func(datatype.SessionID) (*channel.Session, bool), describe func(datatype.SessionID) (SessionDescriptor, bool), opt SessionResolvers) *OperationalSessionLookup {
	tb.Helper()
	l, err := NewOperationalSessionLookup(get, describe, opt)
	if err != nil {
		tb.Fatal(err)
	}
	return l
}

// TestOperationalSessionLookupDescriptorResolver (review #27): the
// constructor refuses a missing session getter and a missing descriptor
// resolver, each with its port error; the zero adapter and a nil one
// answer (_, false); a built one answers through its resolver.
func TestOperationalSessionLookupDescriptorResolver(t *testing.T) {
	t.Parallel()
	if _, err := NewOperationalSessionLookup(noSession, nil, SessionResolvers{}); !errors.Is(err, ErrSessionDescriptorResolverMissing) {
		t.Fatalf("without a descriptor resolver: %v, want ErrSessionDescriptorResolverMissing", err)
	}
	if _, err := NewOperationalSessionLookup(nil, noDescriptor, SessionResolvers{}); !errors.Is(err, ErrSessionLookupMissing) {
		t.Fatalf("without a session getter: %v, want ErrSessionLookupMissing", err)
	}
	zero := &OperationalSessionLookup{}
	if descriptorResolutionWired(zero) {
		t.Fatal("the zero adapter reports a wired descriptor resolver")
	}
	if d, ok := zero.DescriptorFor(7); ok || d.AuthMode != datatype.AuthModeNone {
		t.Fatalf("zero DescriptorFor(7) = (%+v, %v), want the zero descriptor and false", d, ok)
	}
	want := SessionDescriptor{AuthMode: datatype.AuthModeCASE, Fabric: 2, PeerNodeID: 0x10}
	wired := mustSessionLookup(t, noSession, func(id datatype.SessionID) (SessionDescriptor, bool) {
		return want, id == 7
	}, SessionResolvers{})
	if !descriptorResolutionWired(wired) {
		t.Fatal("a built adapter does not report a wired descriptor resolver")
	}
	if d, ok := wired.DescriptorFor(7); !ok || d.Fabric != 2 || d.PeerNodeID != 0x10 {
		t.Fatalf("wired DescriptorFor(7) = (%+v, %v), want (%+v, true)", d, ok, want)
	}
	if _, ok := wired.DescriptorFor(8); ok {
		t.Fatal("wired DescriptorFor(8) = known, want unknown")
	}
	var nilLookup *OperationalSessionLookup
	if descriptorResolutionWired(nilLookup) {
		t.Fatal("nil adapter reports a wired descriptor resolver")
	}
	if _, ok := nilLookup.DescriptorFor(7); ok {
		t.Fatal("nil adapter DescriptorFor = known")
	}
	var _ SessionDescriptorResolver = (*OperationalSessionLookup)(nil)
}

// paseIs5 describes session 5 as a PASE session and every other one as a
// CASE session, each without a fabric: the AdoptFabric tests' lookup.
func paseIs5(id datatype.SessionID) (SessionDescriptor, bool) {
	if id == 5 {
		return SessionDescriptor{AuthMode: datatype.AuthModePASE}, true
	}
	return SessionDescriptor{AuthMode: datatype.AuthModeCASE}, true
}
