// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"slices"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
)

// SpoilAvStream puts an entry the schema refuses into each of a's stream
// lists, as a table that went wrong would have it: every later change that
// publishes a list is refused, until mend takes the entries out.
func SpoilAvStream(a *AvStream) (mend func()) {
	const id = 0xFFF0
	a.mu.Lock()
	defer a.mu.Unlock()
	a.videos = append(a.videos, csdef.VideoStreamStruct{VideoStreamId: id, StreamUsage: 0xFF})
	a.audios = append(a.audios, csdef.AudioStreamStruct{AudioStreamId: id, StreamUsage: 0xFF})
	a.snapshots = append(a.snapshots, csdef.SnapshotStreamStruct{SnapshotStreamId: id, ImageCodec: 0xFF})
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.videos = slices.DeleteFunc(a.videos, func(s csdef.VideoStreamStruct) bool { return s.VideoStreamId == id })
		a.audios = slices.DeleteFunc(a.audios, func(s csdef.AudioStreamStruct) bool { return s.AudioStreamId == id })
		a.snapshots = slices.DeleteFunc(a.snapshots, func(s csdef.SnapshotStreamStruct) bool { return s.SnapshotStreamId == id })
	}
}

// SpoilZones is [SpoilAvStream] for z's zones.
func SpoilZones(z *Zones) (mend func()) {
	const id = 0xFFF0
	z.mu.Lock()
	defer z.mu.Unlock()
	z.zones = append(z.zones, zmdef.ZoneInformationStruct{ZoneId: id, ZoneSource: 0xFF})
	return func() {
		z.mu.Lock()
		defer z.mu.Unlock()
		z.zones = slices.DeleteFunc(z.zones, func(zone zmdef.ZoneInformationStruct) bool { return zone.ZoneId == id })
	}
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

// SpoilProvider is [SpoilAvStream] for p's sessions: the entry is of a
// fabric no test uses.
func SpoilProvider(p *Provider) (mend func()) {
	const id = 0xFFF0
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessions = append(p.sessions, wpdef.WebRTCSessionStruct{Id: id, StreamUsage: 0xFF, FabricIndex: 0xFE})
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.sessions = slices.DeleteFunc(p.sessions, func(s wpdef.WebRTCSessionStruct) bool { return s.Id == id })
	}
}
