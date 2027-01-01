// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// laterSchedule is how long the node waits between two attempts at what its store
// refused or did not return: a passing cause (a busy database, one I/O error) is
// over in seconds, and one that lasts, a full disk, costs an attempt every five
// minutes.
var laterSchedule = clock.RetrySchedule{
	InitialInterval: time.Second,
	BackoffFactor:   2,
	MaximumInterval: 5 * time.Minute,
}

// laterWork is what the node could not do against its store and tries again while it
// runs. What is asked for before the end of Start waits for it: New and a start that
// fails leave no goroutine behind.
type laterWork struct {
	mu sync.Mutex
	// ready is set at the end of Start.
	ready bool
	// due are the jobs not done yet, by what they are about.
	due map[string]*laterJob
}

// laterJob is one of them. try does what it can and reports whether nothing is
// left.
type laterJob struct {
	try func(ctx context.Context) (done bool)
	// atStop: the stop tries it once more.
	atStop bool
	// running: a keeper tries it. again: it was asked for since the last try began.
	running, again bool
}

// tryLater has try run while the node runs, [laterSchedule] apart, until it reports
// that it is done. what names the work: asked for again while it is due, it goes on
// with the schedule it has.
func (n *Node) tryLater(what string, try func(ctx context.Context) (done bool)) {
	n.addLater(what, &laterJob{try: try})
}

// saveLater is [Node.tryLater] for one write the store refused with err, which it
// logs; the stop tries it once more. save must write what holds then.
func (n *Node) saveLater(ctx context.Context, what string, err error, save func(ctx context.Context) error) {
	n.logger.WarnContext(ctx, "node.store.write_refused", slog.String("what", what), slog.Any("err", err),
		slog.String("detail", "the node goes on without it and writes it once its store takes writes again"))
	n.addLater(what, &laterJob{atStop: true, try: func(ctx context.Context) bool {
		if err := save(ctx); err != nil {
			n.logger.DebugContext(ctx, "node.store.write_still_refused", slog.String("what", what), slog.Any("err", err))
			return false
		}
		n.logger.InfoContext(ctx, "node.store.written_late", slog.String("what", what))
		return true
	}})
}

func (n *Node) addLater(what string, j *laterJob) {
	l := &n.later
	l.mu.Lock()
	defer l.mu.Unlock()
	if had := l.due[what]; had != nil {
		had.try, had.again = j.try, true
		return
	}
	if l.due == nil {
		l.due = map[string]*laterJob{}
	}
	l.due[what] = j
	if l.ready {
		n.keepTryingLocked(what, j)
	}
}

// beginLater starts the jobs asked for since New; the end of Start.
func (n *Node) beginLater() {
	l := &n.later
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ready = true
	for what, j := range l.due {
		if !j.running {
			n.keepTryingLocked(what, j)
		}
	}
}

// keepTryingLocked starts j's keeper, unless the node stops. n.later.mu is held.
func (n *Node) keepTryingLocked(what string, j *laterJob) {
	j.running = n.goKeeper(func() {
		waits := laterSchedule.Intervals(func() float64 { return 0 })
		for {
			wait, _ := waits.Next()
			if !clock.Sleep(n.cfg.Clock, wait, n.windowLife.Done()) || n.attempt(n.windowLife, what, j) {
				return
			}
		}
	})
}

// attempt runs j once and reports whether it is done, and no longer due.
func (n *Node) attempt(ctx context.Context, what string, j *laterJob) (done bool) {
	l := &n.later
	l.mu.Lock()
	j.again = false
	try := j.try
	l.mu.Unlock()
	done = try(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	done = done && !j.again
	if done {
		delete(l.due, what)
	}
	return done
}

// saveDue tries every write still due once: the stop's, after which nobody does.
func (n *Node) saveDue(ctx context.Context) {
	l := &n.later
	l.mu.Lock()
	due := maps.Clone(l.due)
	l.mu.Unlock()
	for _, what := range slices.Sorted(maps.Keys(due)) {
		if j := due[what]; j.atStop {
			n.attempt(context.WithoutCancel(ctx), what, j)
		}
	}
}
