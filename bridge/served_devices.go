// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/endpoint"
)

// servedDevices is the component that knows whose servers run and what the devices
// that were taken out of the topology left behind. Its lock is a leaf: it may be taken
// with [Bridge.mu] held, and no state is called under it.
type servedDevices struct {
	mu sync.Mutex
	// topology is the one whose servers run: the one the last swap installed, nil once
	// Stop ended the run. gen counts its changes ([Bridge.reconcileQuiescers]).
	topology *endpoint.Topology
	gen      uint64
	// left are the kept states of the devices taken out, in the order they left: each
	// goes to the server of its place once the device is back, or ends with
	// [Bridge.DropKeptStates]. Those of a device without a key end with the run.
	left []placedState
}

// install makes t the topology whose servers run, nil for none.
func (d *servedDevices) install(t *endpoint.Topology) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.topology = t
	d.gen++
	d.dropNumberedLocked()
}

// current is the topology whose servers run, nil for none, and its number.
func (d *servedDevices) current() (t *endpoint.Topology, gen uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.topology, d.gen
}

// generation is the number of [servedDevices.current] alone.
func (d *servedDevices) generation() uint64 {
	_, gen := d.current()
	return gen
}

func (d *servedDevices) addLeft(states []placedState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.left = append(d.left, states...)
	d.dropNumberedLocked()
}

// dropNumberedLocked lets go of what only a number finds once no server runs: in the
// next run the number may be another device's.
func (d *servedDevices) dropNumberedLocked() {
	if d.topology == nil {
		d.left = slices.DeleteFunc(d.left, func(s placedState) bool { return s.place.key == "" })
	}
}

// takeLeft removes the states that pick picks and returns them. pick may ask servers,
// so it runs without the lock.
func (d *servedDevices) takeLeft(pick func(s placedState) bool) []placedState {
	picked := slices.DeleteFunc(d.allLeft(), func(s placedState) bool { return !pick(s) })
	d.mu.Lock()
	defer d.mu.Unlock()
	var taken, rest []placedState
	for _, s := range d.left {
		if slices.ContainsFunc(picked, func(p placedState) bool { return p.place == s.place && p.server == s.server }) {
			taken = append(taken, s)
		} else {
			rest = append(rest, s)
		}
	}
	d.left = rest
	return taken
}

func (d *servedDevices) allLeft() []placedState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.left)
}
