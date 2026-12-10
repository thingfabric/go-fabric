// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package updates

import (
	"log/slog"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/internal/observe"
)

// observerPanic is the line a panicking observer is logged with.
const observerPanic = "ota.manager.observer_panic"

// observers deliver the manager's events in order on a goroutine of their
// own, never under the manager's lock.
type observers struct {
	list observe.Listeners[softwareupdate.UpdateEvent]
	// count is the number of registered observers: an event with none is
	// dropped.
	count   atomic.Int32
	log     *slog.Logger
	mu      sync.Mutex
	queue   []softwareupdate.UpdateEvent
	running bool
	closed  bool
}

// Observe is [controller.SoftwareUpdates].Observe, whose documentation states
// the contract.
func (m *Manager) Observe(fn func(softwareupdate.UpdateEvent)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	var active atomic.Bool
	active.Store(true)
	m.obs.count.Add(1)
	remove := m.obs.list.Add(func(ev softwareupdate.UpdateEvent) {
		if active.Load() {
			fn(ev)
		}
	})
	return func() {
		if active.Swap(false) {
			m.obs.count.Add(-1)
		}
		remove()
	}
}

// emit queues ev for the observers; with none, or once closed, it is
// dropped.
func (m *Manager) emit(ev softwareupdate.UpdateEvent) {
	if m.emitted != nil {
		m.emitted(ev)
	}
	o := &m.obs
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.count.Load() == 0 {
		return
	}
	o.queue = append(o.queue, ev)
	if !o.running {
		o.running = true
		go o.deliver()
	}
}

// deliver hands the queued events to the observers registered when each
// is taken, until the queue is empty.
func (o *observers) deliver() {
	for {
		o.mu.Lock()
		if len(o.queue) == 0 {
			o.running = false
			o.mu.Unlock()
			return
		}
		ev := o.queue[0]
		o.queue[0] = softwareupdate.UpdateEvent{}
		o.queue = o.queue[1:]
		o.mu.Unlock()
		o.list.Emit(o.log, observerPanic, ev.Kind.String(), ev)
	}
}

// close drops later events. The queued ones are still delivered, on the
// delivery goroutine, which close does not wait for: an observer may close
// the manager — the controller, say — from its callback.
func (o *observers) close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
}
