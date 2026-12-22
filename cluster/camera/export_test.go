// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
)

// SetAvStreamCommitRefusal makes every later change of a's tables call
// refuse first and fail with its error, as a table the schema refuses
// does; nil restores the production path.
func SetAvStreamCommitRefusal(a *AvStream, refuse func() error) {
	a.refuseForTests = refuse
}

// SetZoneCommitRefusal is [SetAvStreamCommitRefusal] for z's tables.
func SetZoneCommitRefusal(z *Zones, refuse func() error) {
	z.refuseForTests = refuse
}

// SetEvictHook makes p call hook between the admission of a new session
// and the removal of the victim it names; nil restores the production
// path.
func SetEvictHook(p *Provider, hook func(victim wpdef.WebRTCSessionStruct)) {
	p.beforeEvictForTests = hook
}

// SetChangeHeldHook makes every later change of r's table call hook under
// r's publication lock once the change is stored; nil restores the
// production path.
func SetChangeHeldHook(r *Requestor, hook func()) {
	r.heldForTests = hook
}

// LockDeliver takes r's delivery lock exclusively, as an End's removal
// does, until the returned unlock.
func LockDeliver(r *Requestor) (unlock func()) {
	r.deliver.Lock()
	return r.deliver.Unlock
}

// EndsHeld is how many Ends p's queue holds across fabrics — reserved and
// not yet released after their send.
func EndsHeld(p *Provider) int {
	p.ends.mu.Lock()
	defer p.ends.mu.Unlock()
	n := 0
	for _, h := range p.ends.held {
		n += h
	}
	return n
}
