// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"cmp"
	"container/heap"
	"container/list"
	"time"
	"unsafe"
)

// recordAges is every cached record in the two orders the cache ends records
// in: by the time each expires, and by the time each was installed or
// refreshed, which is the order the cache's bound evicts them in
// ([Names.evictOverflow]). The latter is two lists, the records of names a
// resolution observes ([Name.isResolved]) being evicted last. The zero value is
// ready for use.
type recordAges struct {
	of              map[*Record]*recordAge
	due             expiryHeap
	plain, resolved list.List
	seq             uint64
	// bytes is what the records' texts take ([heldBytes]).
	bytes int
}

// recordAge is one record's place in both orders.
type recordAge struct {
	rec *Record
	// seq is the order the records were added in: which of two that expire at
	// one time goes first.
	seq   uint64
	index int // in due
	// at is its element in list.
	list *list.List
	at   *list.Element
}

func (a *recordAges) len() int { return len(a.of) }

// evictsWith is the list a record is evicted from.
func (a *recordAges) evictsWith(resolved bool) *list.List {
	if resolved {
		return &a.resolved
	}
	return &a.plain
}

// heldBytes is what the texts of rec take in the cache: the name and the target
// or the entries, once in the record and once in the key it is found by, where
// an entry stands in hexadecimal ([recordKey]), and an entry's slice header.
// What every record takes beside them the number of records bounds.
func heldBytes(rec *Record) int {
	size := 2 * (len(rec.Name) + len(rec.PTR) + len(rec.SRV.Target))
	for _, e := range rec.TXT {
		size += int(unsafe.Sizeof(e)) + 3*len(e) + 1
	}
	return size
}

// add takes up rec, which is newest now; a record it has already stays where it
// is.
func (a *recordAges) add(rec *Record, resolved bool) {
	if a.of[rec] != nil {
		return
	}
	if a.of == nil {
		a.of = make(map[*Record]*recordAge)
	}
	a.seq++
	age := &recordAge{rec: rec, seq: a.seq, list: a.evictsWith(resolved)}
	age.at = age.list.PushBack(rec)
	a.of[rec] = age
	a.bytes += heldBytes(rec)
	heap.Push(&a.due, age)
}

// remove forgets rec, if it is there.
func (a *recordAges) remove(rec *Record) {
	age := a.of[rec]
	if age == nil {
		return
	}
	delete(a.of, rec)
	a.bytes -= heldBytes(rec)
	age.list.Remove(age.at)
	heap.Remove(&a.due, age.index)
}

// reclassify moves rec to the list resolved says, at its back as a refresh
// would, unless it is there.
func (a *recordAges) reclassify(rec *Record, resolved bool) {
	age, to := a.of[rec], a.evictsWith(resolved)
	if age == nil || age.list == to {
		return
	}
	age.list.Remove(age.at)
	age.list, age.at = to, to.PushBack(rec)
}

// oldest is the record the cache's bound evicts next, nil without any.
func (a *recordAges) oldest() *Record {
	front := a.plain.Front()
	if front == nil {
		front = a.resolved.Front()
	}
	if front == nil {
		return nil
	}
	rec, _ := front.Value.(*Record)
	return rec
}

// takeDue removes and returns the record that expires first when its time has
// come at now, nil when none's has.
func (a *recordAges) takeDue(now time.Time) *Record {
	if len(a.due) == 0 || a.due[0].rec.ExpiresAt.After(now) {
		return nil
	}
	rec := a.due[0].rec
	a.remove(rec)
	return rec
}

// next is when the next record expires, zero without any.
func (a *recordAges) next() time.Time {
	if len(a.due) == 0 {
		return time.Time{}
	}
	return a.due[0].rec.ExpiresAt
}

// expiryHeap has the record that expires first at its top (container/heap).
type expiryHeap []*recordAge

func (h expiryHeap) Len() int { return len(h) }

func (h expiryHeap) Less(i, j int) bool {
	return cmp.Or(h[i].rec.ExpiresAt.Compare(h[j].rec.ExpiresAt), cmp.Compare(h[i].seq, h[j].seq)) < 0
}

func (h expiryHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}

func (h *expiryHeap) Push(x any) {
	age, _ := x.(*recordAge)
	age.index = len(*h)
	*h = append(*h, age)
}

func (h *expiryHeap) Pop() any {
	last := len(*h) - 1
	age := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	return age
}
