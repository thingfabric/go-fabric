// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import (
	"crypto/rand"
	"encoding/binary"
	"sync/atomic"

	"thingfabric.dev/go-fabric/datatype"
)

// DataVersionTracker is a per-cluster monotonic counter satisfying the
// [ClusterDataVersion] contract. Every attribute write that changed a
// value SHOULD call [DataVersionTracker.Bump] so subscribers see a fresh
// version number in their cached state; a write that changed nothing
// leaves it, and the server's [ClusterServer.MatterWrite] answers it
// with an empty changed.
//
// A cluster's data version is a Matter concept, so the counter lives
// with the other Matter port contracts rather than in the host type
// package. Both sides that embed it reach it from here: the cluster
// servers under cluster and the model packages
// on the host side, neither of which then depends on the
// other.
//
// Three facts govern its behaviour: the counter is monotonic (wrapping
// past 0xFFFFFFFF to 0), it is per-cluster, and it starts at a uniformly
// random uint32, 0 included, rather than at a fixed 1 or 0.
//
// Mirrors matter.js's per-cluster datasource version
// (packages/node/src/behavior/state/managed/Datasource.ts:763,
// `entropy.randomUint32`, advanced at :856-865, at effbe2151). The
// initial value is a uniformly random uint32, 0 included, chosen at first
// access — matter.js samples observed in the field carry values like
// 3408898508 / 3191265986 / 2061169561 (per-cluster initial randoms).
// Apple Home's MTRDevice
// cache appears to treat a uniform DataVersion=1 across every cluster
// as an "uninitialised" signal and refuses to persist those clusters
// to its on-disk cache (surface symptom: `Storing cluster information
// count: 3` despite 207 attribute reports landing live). Random init
// makes each (endpoint, cluster) carry a distinct DataVersion before
// the first mutation, which is what Apple looks for.
//
// 0 is a version like any other: neither the generator nor the wrap
// skips it, as matter.js's entropy.randomUint32
// (packages/general/src/util/Entropy.ts:26-28) and advanceVersion
// (Datasource.ts:862-864) do not, at effbe2151 (owner decision 146).
//
// Usage:
//
//	type MyCluster struct {
//	    dv contract.DataVersionTracker // unexported: Bump is no method of the server
//	    // ...
//	}
//
//	func (c *MyCluster) MatterDataVersion() datatype.DataVersion { return c.dv.Current() }
//
//	func (c *MyCluster) MatterWrite(...) error {
//	    // do mutation; when it changed a value:
//	    c.dv.Bump()
//	    return nil
//	}
type DataVersionTracker struct {
	// v packs the version (the low 32 bits) and whether one is installed
	// ([installedVersion]): 0 is an ordinary version, not the "none
	// installed yet" state (owner decision 146, review II,
	// F-db021da0-17). matter.js's datasource version starts at a random
	// uint32 and wraps to 0, and is compared by `!== undefined`, never by
	// truthiness (packages/node/src/behavior/state/managed/Datasource.ts:763,
	// :856-865 at effbe2151; AttributeWriteResponse.ts:261-264,
	// AttributeReadResponse.ts:276-281).
	v atomic.Uint64
}

// installedVersion marks a tracker's packed state as holding a version.
const installedVersion = uint64(1) << 32

// initialDataVersion returns a uniformly-random uint32, the first
// DataVersion of every tracker — 0 included, as matter.js's
// entropy.randomUint32 (Datasource.ts:763 at effbe2151). Unexported (review 2026-11
// W5-api-12): a host that replaced it changed every server's first
// DataVersion process-wide.
func initialDataVersion() datatype.DataVersion {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure on this platform is fatal — the daemon
		// cannot ship Subscribe-Initial with a deterministic-looking
		// DataVersion fallback (Apple-cache regression). Panic
		// surfaces the configuration problem at start-up rather than
		// silently degrading.
		panic("contract: crypto/rand.Read failed: " + err.Error())
	}
	return datatype.DataVersion(binary.BigEndian.Uint32(b[:]))
}

// Current returns the current DataVersion. On first access on a fresh
// tracker, a uniformly-random uint32 is installed via CAS so every
// subsequent reader sees the same value until [Bump] advances it.
func (d *DataVersionTracker) Current() datatype.DataVersion {
	if v := d.v.Load(); v&installedVersion != 0 {
		return datatype.DataVersion(v) //nolint:gosec // G115: the low 32 bits are the version
	}
	// Race-tolerant init: only the first CAS wins, every other caller
	// reloads and observes the installed value.
	d.v.CompareAndSwap(0, installedVersion|uint64(initialDataVersion()))
	return datatype.DataVersion(d.v.Load()) //nolint:gosec // G115: the low 32 bits are the version
}

// Bump increments the DataVersion and returns the new value. The first
// call on a fresh tracker installs the random initial value first (via
// [Current]) and then advances by 1.
//
// Wrap-around past 0xFFFFFFFF to 0 is intentional and fine — the IM
// filter comparison uses == so any increment signals "cluster changed",
// and 0 is a version like any other (matter.js advanceVersion wraps to
// 0, Datasource.ts:856-865 at effbe2151; owner decision 146).
func (d *DataVersionTracker) Bump() datatype.DataVersion {
	// Ensure the random initial value is installed before incrementing.
	_ = d.Current()
	for {
		old := d.v.Load()
		next := installedVersion | uint64(uint32(old)+1) //nolint:gosec // G115: the low 32 bits are the version
		if d.v.CompareAndSwap(old, next) {
			return datatype.DataVersion(next) //nolint:gosec // G115: the low 32 bits are the version
		}
	}
}
