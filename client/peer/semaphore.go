// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// ErrSemaphoreClosed is a slot request of a closed [Semaphore].
var ErrSemaphoreClosed = errors.New("peer: semaphore closed")

// Semaphore is the throttle of a network profile: it bounds how many
// exchanges run at once, and how soon one may begin after another. Whoever
// wants to begin obtains a [Slot] and closes it when done. It is safe for
// concurrent use.
//
// The delay between two grants also holds back a slot that becomes free while
// somebody waits: that request waits a whole delay from then on, however long
// ago the last grant was. This, the order of arrival and the timeout of a
// forgotten slot are the behaviour of matter.js's Semaphore
// (packages/general/src/util/Semaphore.ts:70-219 at 2fc8945be).
type Semaphore struct {
	clock   clock.Clock
	slots   int
	delay   time.Duration
	timeout time.Duration

	mu sync.Mutex
	// waiting are the requests in the order of arrival, the hurried of them
	// (obtain) first, in the order they hurried. Each receives its
	// slot, or is closed with the semaphore. While one waits and a slot is
	// free, a pause runs.
	waiting []chan *Slot
	hurried int
	running int
	granted uint64
	// pause is the delay that runs; nil when the next grant may follow.
	pause  clock.Timer
	closed bool
}

// Slot is a grant of a [Semaphore]; Close releases it. It is idempotent.
type Slot struct {
	s       *Semaphore
	once    sync.Once
	timeout clock.Timer
}

// NewSemaphore returns a semaphore of slots (at least one;
// [UnlimitedExchanges] for no limit). After a grant the next one waits for
// delay, and a slot nobody closed is released after timeout; 0 is none of
// either. A nil clk is the system clock.
func NewSemaphore(clk clock.Clock, slots int, delay, timeout time.Duration) *Semaphore {
	return &Semaphore{clock: clock.Or(clk), slots: max(slots, 1), delay: delay, timeout: timeout}
}

// Obtain waits for a slot. The end of ctx ends the wait with its error, and
// so does Close with [ErrSemaphoreClosed].
func (s *Semaphore) Obtain(ctx context.Context) (*Slot, error) { return s.obtain(ctx, nil) }

// obtain is Obtain of a request that goes ahead of every other once hurry is
// closed, but for those that hurried before it.
func (s *Semaphore) obtain(ctx context.Context, hurry <-chan struct{}) (*Slot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	granted := make(chan *Slot, 1)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrSemaphoreClosed
	}
	s.waiting = append(s.waiting, granted)
	s.grantLocked()
	s.mu.Unlock()
	for {
		select {
		case slot := <-granted:
			if slot == nil {
				return nil, ErrSemaphoreClosed
			}
			return slot, nil
		case <-ctx.Done():
			s.withdraw(granted)
			return nil, ctx.Err()
		case <-hurry:
			hurry = nil
			s.hurry(granted)
		}
	}
}

// hurry moves a request that still waits behind the hurried ones.
func (s *Semaphore) hurry(request chan *Slot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.waiting, request); i >= 0 {
		s.waiting = slices.Insert(slices.Delete(s.waiting, i, i+1), s.hurried, request)
		s.hurried++
	}
}

// withdraw takes back a request; a slot it was granted meanwhile is released.
func (s *Semaphore) withdraw(request chan *Slot) {
	s.mu.Lock()
	i := slices.Index(s.waiting, request)
	if i >= 0 {
		s.waiting = slices.Delete(s.waiting, i, i+1)
		if i < s.hurried {
			s.hurried--
		}
	}
	s.mu.Unlock()
	if i < 0 {
		(<-request).Close()
	}
}

// grantLocked hands out slots until none is free, nobody waits or a pause
// runs.
func (s *Semaphore) grantLocked() {
	for len(s.waiting) > 0 && s.running < s.slots && s.pause == nil {
		request := s.waiting[0]
		s.waiting = s.waiting[1:]
		s.hurried = max(s.hurried-1, 0)
		s.running++
		s.granted++
		s.pauseLocked()
		slot := &Slot{s: s}
		if s.timeout > 0 {
			slot.timeout = s.clock.AfterFunc(s.timeout, slot.Close)
		}
		request <- slot
	}
}

// pauseLocked begins the delay before the next grant, unless one runs.
func (s *Semaphore) pauseLocked() {
	if s.delay <= 0 || s.pause != nil {
		return
	}
	s.pause = s.clock.AfterFunc(s.delay, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.pause = nil
		s.grantLocked()
	})
}

// Close releases the slot.
func (sl *Slot) Close() {
	if sl == nil {
		return
	}
	sl.once.Do(func() {
		s := sl.s
		s.mu.Lock()
		defer s.mu.Unlock()
		// The timeout is read under the lock grantLocked sets it under: the
		// timer may fire before the grant has returned.
		if sl.timeout != nil {
			sl.timeout.Stop()
		}
		s.running--
		if len(s.waiting) > 0 {
			s.pauseLocked()
			s.grantLocked()
		}
	})
}

// Running is the number of slots in use.
func (s *Semaphore) Running() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Granted is the number of slots granted since the semaphore was made: it
// tells which profile an interaction went through.
func (s *Semaphore) Granted() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.granted
}

// Count is the number of waiting requests.
func (s *Semaphore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.waiting)
}

// Close fails every waiting and every later request. A slot in use stays its
// holder's to close.
func (s *Semaphore) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, request := range s.waiting {
		close(request)
	}
	s.waiting, s.hurried = nil, 0
	if s.pause != nil {
		s.pause.Stop()
		s.pause = nil
	}
}
