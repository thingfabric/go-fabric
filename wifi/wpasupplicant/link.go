// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package wpasupplicant

import (
	"bytes"
	"context"
	"sync"

	"thingfabric.dev/go-fabric/contract"
)

// queue is what the run loop hands to a reader without waiting for it.
type queue[T any] struct {
	mu    sync.Mutex
	items []T
	// more is signalled (one slot) when items grew.
	more chan struct{}
}

func newQueue[T any]() *queue[T] { return &queue[T]{more: make(chan struct{}, 1)} }

// push queues item; it never blocks.
func (q *queue[T]) push(item T) {
	q.mu.Lock()
	q.items = append(q.items, item)
	q.mu.Unlock()
	select {
	case q.more <- struct{}{}:
	default:
	}
}

// next takes the oldest item, if any.
func (q *queue[T]) next() (item T, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return item, false
	}
	item = q.items[0]
	var none T
	q.items[0] = none
	q.items = q.items[1:]
	return item, true
}

// link is what the driver knows of the radio's link to the network it joined,
// between its joins, and who hears of a change ([Driver.WatchLink]). The
// driver's mu guards it.
type link struct {
	watchers map[*queue[contract.WiFiLinkChange]]struct{}
	// ssid is the network the driver joined, nil while the radio is not to be on
	// one of the driver's; up is whether the radio is on it, as told last.
	ssid []byte
	up   bool
	// moving: a join or a disconnect moves the radio, and its caller learns the
	// outcome from it.
	moving bool
	// settling: a join that failed selected ssid again. It counts as on it, as
	// CurrentNetwork says, and the states on the way there are not a loss.
	settling bool
}

func (l *link) tellLocked(c contract.WiFiLinkChange) {
	for w := range l.watchers {
		w.push(c)
	}
}

// joinedLocked: a join put the radio on ssid.
func (l *link) joinedLocked(ssid []byte) {
	l.ssid, l.up, l.settling = bytes.Clone(ssid), true, false
}

// returnedLocked: a join failed, and the radio went back to the network the
// driver joined before, or else is on none of the driver's.
func (l *link) returnedLocked(ours bool) {
	if !ours {
		l.ssid = nil
	}
	l.up = l.ssid != nil
	l.settling = l.up
}

// leftLocked: the driver took the radio off its network.
func (l *link) leftLocked() { l.ssid, l.up, l.settling = nil, false, false }

// lostLocked tells that the radio is no longer on its network, with the
// interface's own reason when it gave one.
func (l *link) lostLocked(reason *int32) {
	if !l.up {
		return
	}
	l.up, l.settling = false, false
	l.tellLocked(contract.WiFiLinkChange{SSID: bytes.Clone(l.ssid), Status: statusOtherFailure, ErrorValue: reason})
}

// forgottenLocked tells that the radio is there and knows no network of the
// driver's.
func (l *link) forgottenLocked() {
	l.leftLocked()
	l.tellLocked(contract.WiFiLinkChange{Status: statusOtherFailure, NeedsJoin: true})
}

// followLocked reads a State of the interface between the driver's joins. A
// state on the way to "completed" says nothing: the radio passes it also when it
// changes its access point within the network.
func (l *link) followLocked(state string, reason *int32) {
	if l.ssid == nil || l.moving {
		return
	}
	switch state {
	case stateCompleted:
		l.settling = false
		if !l.up {
			l.up = true
			l.tellLocked(contract.WiFiLinkChange{SSID: bytes.Clone(l.ssid), Connected: true, Status: statusSuccess})
		}
	case stateDisconnected, stateInactive, stateScanning, stateInterfaceDisabled:
		if !l.settling {
			l.lostLocked(reason)
		}
	}
}

var _ contract.WiFiLinkWatcher = (*Driver)(nil)

// WatchLink implements contract.WiFiLinkWatcher, for as many watchers as ask. It
// reports the link to the network the driver joined: lost when the interface's
// State leaves it, with wpa_supplicant's DisconnectReason when the change carries
// it, and back once the State is "completed" again, which wpa_supplicant brings
// about by itself after an access point's outage. When wpa_supplicant ends or
// lets go of the interface, the link is lost too, and once the driver has the
// interface again the change says that the radio needs a join, because the
// network was nowhere but in that process. It ends with ctx or the driver.
func (d *Driver) WatchLink(ctx context.Context, report func(contract.WiFiLinkChange)) {
	q := newQueue[contract.WiFiLinkChange]()
	d.mu.Lock()
	d.link.watchers[q] = struct{}{}
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.link.watchers, q)
		d.mu.Unlock()
	}()
	for ctx.Err() == nil {
		if c, ok := q.next(); ok {
			report(c)
			continue
		}
		select {
		case <-ctx.Done():
		case <-d.closed:
			return
		case <-q.more:
		}
	}
}
