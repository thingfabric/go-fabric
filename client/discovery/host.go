// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"net/netip"
	"strings"
)

// HostState is a host name's addresses as cached: a snapshot, safe to keep.
type HostState struct {
	// Host is the name, without the trailing dot.
	Host string
	// Addresses are those of its A and AAAA records in installation order;
	// an fe80::/10 one is zoned to the interface its record arrived on.
	// None once the last record went.
	Addresses []netip.Addr
}

// Host is the state of a host name, matched ignoring case, as it is cached
// now; without addresses for a name the cache does not hold and on a closed
// cache. It keeps nothing in the cache. An SRV record's target is held by
// that record, so its addresses are cached without a [Names.WatchHost].
func (n *Names) Host(host string) HostState {
	if n.open() {
		defer n.mu.Unlock()
		if nm := n.maybeGet(host); nm != nil {
			return nm.hostState()
		}
	}
	return HostState{Host: strings.TrimSuffix(host, ".")}
}

// WatchHost calls fn with the state of a host name after each coalesced
// change of its records, the loss of the last one included, until the
// returned stop is called. It keeps the name in the cache, so its records
// are admitted, and reports changes only: read [Names.Host] after WatchHost
// for the state to start from. fn runs under the rule for callbacks
// ([Names]). stop is idempotent; once it returned no call of fn starts, and
// one in progress on another goroutine may still finish.
// Mirrors the observer matter.js's border-router registry keeps on an SRV
// target (#attachTargetObserver,
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:518-543 at
// 2fc8945be).
func (n *Names) WatchHost(host string, fn func(HostState)) (stop func()) {
	w := &hostWatch{n: n, fn: fn}
	n.turn(func() {
		nm := n.get(host)
		w.hold = nm.observe(func(Changes) { w.tell(nm.hostState()) })
	})
	return func() { n.turn(w.stop) }
}

// hostWatch is one [Names.WatchHost].
type hostWatch struct {
	n       *Names
	fn      func(HostState)
	hold    *nameHold
	stopped bool
}

func (w *hostWatch) stop() {
	w.stopped = true
	w.hold.release()
}

// tell puts a call of fn in the outbox; it is dropped when the watch has
// stopped by the time it is due.
func (w *hostWatch) tell(st HostState) {
	w.n.outbox.Add(func() {
		w.n.mu.Lock()
		stopped := w.stopped
		w.n.mu.Unlock()
		if !stopped {
			w.fn(st)
		}
	})
}

func (n *Name) hostState() HostState {
	st := HostState{Host: n.qname}
	for _, r := range n.records.values() {
		if ip, ok := ipOf(r); ok {
			st.Addresses = append(st.Addresses, ip)
		}
	}
	return st
}
