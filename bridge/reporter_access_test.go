// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"time"
)

// Test access to the reporter component's state: the only test file that
// may touch its fields (TestBridgeComponentStateIsPrivate). A test reads
// and seeds the report tables through these, as the report path would.

func (r *reporter) counterOwnerMap() *sync.Map   { return &r.counterOwner }
func (r *reporter) sendErrorCountMap() *sync.Map { return &r.sendErrorCount }
func (r *reporter) accessMap() *sync.Map         { return &r.access }
func (r *reporter) exchangeOwnerMap() *sync.Map  { return &r.exchangeOwner }
func (r *reporter) subExchangeMap() *sync.Map    { return &r.subExchange }
func (r *reporter) targetMap() *sync.Map         { return &r.targets }

// lockUpdates and unlockUpdates take and release the send-error lock.
func (r *reporter) lockUpdates()   { r.updateMu.Lock() }
func (r *reporter) unlockUpdates() { r.updateMu.Unlock() }

// setChunkTimeoutOverride pins the per-chunk StatusResponse wait bound.
func (r *reporter) setChunkTimeoutOverride(d time.Duration) { r.chunkTimeoutOverride = d }

// locksFree reports whether the reporter's leaf locks are free at this
// moment.
func (r *reporter) locksFree() bool {
	for _, mu := range []*sync.Mutex{&r.updateMu, &r.emitMu} {
		if !mu.TryLock() {
			return false
		}
		mu.Unlock()
	}
	return true
}
