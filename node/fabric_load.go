// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// fabricReadSchedule is how long the node waits between two reads of a fabric its
// store did not return: a passing cause (a busy database, one I/O error) is over
// in seconds, and one that lasts costs a read every five minutes.
var fabricReadSchedule = clock.RetrySchedule{
	InitialInterval: time.Second,
	BackoffFactor:   2,
	MaximumInterval: 5 * time.Minute,
}

// fabricReadError is a failed read of what the store holds of a fabric: a later
// read may succeed. Every other cause of an identity that does not load lies in
// what was read, and stays.
type fabricReadError struct{ err error }

func (e *fabricReadError) Error() string { return e.err.Error() }
func (e *fabricReadError) Unwrap() error { return e.err }

// errIdentityMoved is a read of an identity that an AddNOC, an UpdateNOC or a
// removal overtook.
var errIdentityMoved = errors.New("node: the fabric changed while its identity was read")

// readOfFabric is err as a [fabricReadError], unless the store answered that it
// has no such row.
func readOfFabric(err error) error {
	if errors.Is(err, store.ErrFabricNotFound) || errors.Is(err, store.ErrIdentityNotFound) {
		return err
	}
	return &fabricReadError{err: err}
}

// fabricReads is what the store did not return of the node's fabrics and the
// node asks it for again while it runs ([Node.readFabricsAgain]).
type fabricReads struct {
	mu sync.Mutex
	// list is owed while nobody knows which fabrics the store holds, identity
	// for each fabric whose identity was not read.
	list     bool
	identity map[datatype.FabricIndex]bool
	// ready is set at the end of Start: what fails before is asked for again
	// from there on. running is the goroutine that asks.
	ready, running bool
}

// oweFabricList notes that the stored fabrics could not be listed.
func (n *Node) oweFabricList() {
	n.reads.mu.Lock()
	n.reads.list = true
	n.reads.mu.Unlock()
	n.readFabricsAgain(false)
}

// oweIdentity notes that fabricIndex's identity did not load with err, when a
// later read may load it.
func (n *Node) oweIdentity(fabricIndex datatype.FabricIndex, err error) {
	if _, passing := errors.AsType[*fabricReadError](err); !passing {
		return
	}
	n.reads.mu.Lock()
	if n.reads.identity == nil {
		n.reads.identity = map[datatype.FabricIndex]bool{}
	}
	n.reads.identity[fabricIndex] = true
	n.reads.mu.Unlock()
	n.readFabricsAgain(false)
}

// readFabricsAgain starts the goroutine that reads what is owed, unless it runs;
// started is the end of Start, before which nothing is read again. It ends with
// the last debt or with the node's Stop.
func (n *Node) readFabricsAgain(started bool) {
	r := &n.reads
	r.mu.Lock()
	r.ready = r.ready || started
	begin := r.ready && !r.running && (r.list || len(r.identity) > 0)
	r.running = r.running || begin
	r.mu.Unlock()
	if begin && !n.goKeeper(n.keepReadingFabrics) {
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
	}
}

func (n *Node) keepReadingFabrics() {
	waits := fabricReadSchedule.Intervals(func() float64 { return 0 })
	for {
		wait, _ := waits.Next()
		if !clock.Sleep(n.cfg.Clock, wait, n.windowLife.Done()) {
			return
		}
		if n.readOwedFabrics(n.windowLife) {
			return
		}
	}
}

// readOwedFabrics tries each owed read once, and reports whether none is left; the
// goroutine ends then.
func (n *Node) readOwedFabrics(ctx context.Context) (done bool) {
	r := &n.reads
	r.mu.Lock()
	list, owed := r.list, slices.Sorted(maps.Keys(r.identity))
	r.mu.Unlock()
	if list {
		n.listFabricsAgain(ctx)
	}
	for _, idx := range owed {
		err := n.caseIDs.loadMissing(ctx, n.st, idx)
		if _, passing := errors.AsType[*fabricReadError](err); passing {
			n.logger.DebugContext(ctx, "case.identity.still_unread", slog.Int("fabric_index", int(idx)), slog.Any("err", err))
			continue
		}
		r.mu.Lock()
		delete(r.identity, idx)
		r.mu.Unlock()
		switch {
		case err == nil:
			n.logger.InfoContext(ctx, "case.identity.loaded_late", slog.Int("fabric_index", int(idx)))
			n.announceInstalled(ctx, idx)
		case !errors.Is(err, store.ErrFabricNotFound): // a removed fabric owes nothing
			n.logger.WarnContext(ctx, "case.identity.reload_failed", slog.Any("err", err))
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	done = !r.list && len(r.identity) == 0
	r.running = !done
	return done
}

// listFabricsAgain does what Start leaves undone when the store does not list its
// fabrics: it loads them, re-establishes the subscriptions their controllers held
// and announces them; a node that has none opens its own window.
func (n *Node) listFabricsAgain(ctx context.Context) {
	fabrics, err := n.st.ListFabrics(ctx)
	if err != nil {
		n.logger.DebugContext(ctx, "fabrics.still_unread", slog.Any("err", err))
		return
	}
	n.logger.InfoContext(ctx, "fabrics.listed_late", slog.Int("stored_fabrics", len(fabrics)))
	n.reads.mu.Lock()
	n.reads.list = false
	n.reads.mu.Unlock()
	loaded, _ := n.adoptStoredFabrics(ctx, fabrics)
	n.br.ReestablishFormerSubscriptions(ctx)
	for i := range loaded {
		n.announceInstalled(ctx, loaded[i].FabricIndex)
	}
	if len(fabrics) == 0 {
		n.reopenUnlessStopping()
	}
}

// adoptStoredFabrics takes over the fabrics the store lists. The node counts as
// commissioned from this read, before the identities load: from then on an
// administrator can remove the last fabric, and that removal reopens the window
// (reopenIfDecommissionedWhenIdle) only on a node already marked commissioned;
// marking it later would mark it again from a stale count.
func (n *Node) adoptStoredFabrics(ctx context.Context, fabrics []store.FabricRecord) (loaded []store.FabricRecord, failed []error) {
	n.commissioned.Store(len(fabrics) > 0)
	n.settleLocation(ctx, len(fabrics))
	return n.loadStoredFabrics(ctx, fabrics)
}

// loadStoredFabrics loads the CASE identity of every stored fabric and returns
// those it loaded, and one error per fabric whose identity did not load; every
// stored fabric counts as one the host may know of. An identity the store did not
// return is read again while the node runs.
func (n *Node) loadStoredFabrics(ctx context.Context, fabrics []store.FabricRecord) ([]store.FabricRecord, []error) {
	loaded := make([]store.FabricRecord, 0, len(fabrics))
	var failed []error
	for i := range fabrics {
		idx := fabrics[i].FabricIndex
		n.setAnnounced(idx, true)
		if err := n.caseIDs.loadMissing(ctx, n.st, idx); err != nil {
			n.logger.WarnContext(ctx, "case.identity.boot_load_failed", slog.Any("err", err))
			failed = append(failed, fmt.Errorf("node: the CASE identity of fabric %d did not load: %w", idx, err))
			n.oweIdentity(idx, err)
			continue
		}
		loaded = append(loaded, fabrics[i])
	}
	return loaded, failed
}
