// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// cache is one cluster's values and DataVersion — matter.js DatasourceCache
// (packages/node/src/storage/client/DatasourceCache.ts at effbe2151) without
// a write path. matter.js settles the values the peer accepted in the cache
// (RemoteWriteParticipant.ts:59-96); here writes go to the peer, not through
// the cache (BD-Matter-ClientNode-WriteNotThroughCache). Its fields are
// guarded by the node's lock.
type cache struct {
	p       *persister
	ep      datatype.EndpointNumber
	cluster datatype.ClusterID

	values map[datatype.AttributeID]spec.Node
	// sizes is each value's charge ([valueCharge]), bytes their sum: what
	// the cluster's attributes count towards the node's image quota
	// ([structure.imageBytes]).
	sizes map[datatype.AttributeID]int
	bytes int
	// total is the image's running total this cache counts in, nil while
	// it counts in none (structure.attachCache).
	total *int
	// version is the cluster's DataVersion; hasVersion false is
	// Datasource.UNKNOWN_VERSION (DatasourceCache.ts:47-48).
	version    datatype.DataVersion
	hasVersion bool

	// dirty are the keys a buffered write has not flushed;
	// versionDirty the version.
	dirty        map[datatype.AttributeID]struct{}
	versionDirty bool
	erased       bool
	// forgets counts the forgetVersion calls, so a write collected before
	// one stores no version (saveJob.forgets).
	forgets uint64
}

// newCache is a cache seeded with stored values (DatasourceCache.ts:38-49).
func newCache(p *persister, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID]spec.Node, version *datatype.DataVersion) *cache {
	c := &cache{p: p, ep: ep, cluster: cluster, values: values, sizes: map[datatype.AttributeID]int{}, dirty: map[datatype.AttributeID]struct{}{}}
	if c.values == nil {
		c.values = map[datatype.AttributeID]spec.Node{}
	}
	for k, v := range c.values {
		c.setSize(k, valueCharge(v))
	}
	if version != nil {
		c.version, c.hasVersion = *version, true
	}
	return c
}

// externalSet applies what the peer reported — DatasourceCache.externalSet
// and #applyExternal (DatasourceCache.ts:132-174): a nil value deletes the
// key (EndpointStore.ts:104-105), a version replaces the cluster's
// (:151-154); buffered, the keys are marked dirty and the node's flusher
// armed (:156-160), else the store is written now (:161-163).
func (c *cache) externalSet(values map[datatype.AttributeID]*spec.Node, version *datatype.DataVersion) {
	if c.erased {
		return
	}
	if version != nil {
		c.version, c.hasVersion = *version, true
	}
	for k, v := range values {
		if v == nil {
			delete(c.values, k)
			c.setSize(k, 0)
			continue
		}
		c.values[k] = *v
		c.setSize(k, valueCharge(*v))
	}
	if c.p.interval > 0 {
		for k := range values {
			c.dirty[k] = struct{}{}
		}
		if version != nil {
			c.versionDirty = true
		}
		c.p.markDirty(c)
		return
	}
	c.p.save(c, slices.Collect(maps.Keys(values)))
}

// externalSetUnversioned is externalSet with the version set unknown —
// #applyUpdates' UNKNOWN_VERSION (ClientStructure.ts:692-696 at effbe2151).
func (c *cache) externalSetUnversioned(values map[datatype.AttributeID]*spec.Node) {
	if c.erased {
		return
	}
	c.hasVersion = false
	c.versionDirty = c.p.interval > 0
	c.externalSet(values, nil)
}

// forgetVersion makes the version unknown in memory and in the store — a
// flush in hand lands first — and returns the store's error. Mirrors
// matter.js DatasourceCache.forgetVersion
// (packages/node/src/storage/client/DatasourceCache.ts:325-339 at
// effbe2151). The caller holds the node's lock.
func (c *cache) forgetVersion() error {
	if c.erased {
		return nil
	}
	c.hasVersion, c.versionDirty = false, false
	c.forgets++
	return c.p.store.Save(c.p.storeIO(), c.p.nodeID, c.ep, c.cluster, map[datatype.AttributeID][]byte{}, nil)
}

// invalidateVersion forgets the version, so the next wildcard read fetches
// the whole cluster (DatasourceCache.ts:321-323).
func (c *cache) invalidateVersion() { c.hasVersion = false }

// versionPtr is the version, nil when unknown.
func (c *cache) versionPtr() *datatype.DataVersion {
	if !c.hasVersion {
		return nil
	}
	v := c.version
	return &v
}

// discard disables the cache without touching the store
// (DatasourceCache.ts:210-214).
func (c *cache) discard() {
	c.erased = true
	clear(c.dirty)
	c.versionDirty = false
	c.p.remove(c)
}

// erase disables the cache and erases its cluster from the store
// (DatasourceCache.ts:358-361 at effbe2151).
func (c *cache) erase() {
	c.discard()
	if err := c.p.store.EraseCluster(c.p.storeIO(), c.p.nodeID, c.ep, c.cluster); err != nil {
		c.p.log.Warn("matter.controller.client.store_erase_failed", slog.Int("endpoint", int(c.ep)), slog.Uint64("cluster", uint64(c.cluster)), slog.Any("err", err))
	}
}

// setSize records value k's charge; 0 forgets it.
func (c *cache) setSize(k datatype.AttributeID, size int) {
	if c.total != nil {
		*c.total += size - c.sizes[k]
	}
	c.bytes += size - c.sizes[k]
	if size == 0 {
		delete(c.sizes, k)
		return
	}
	c.sizes[k] = size
}

// valueSize is the size of a value's stored form; a value that does not
// encode counts nothing, as the store keeps nothing of it.
func valueSize(n spec.Node) int {
	b, err := encodeValue(n)
	if err != nil {
		return 0
	}
	return len(b)
}

// encodeValue is a value's stored form: its TLV encoding, anonymous.
func encodeValue(n spec.Node) ([]byte, error) {
	enc := tlv.NewEncoder()
	interaction.Raw(n).EncodeTLV(enc, tlv.AnonymousTag())
	return enc.Bytes()
}

// decodeValue reads a stored value.
func decodeValue(b []byte) (spec.Node, error) {
	return spec.ReadElement(tlv.NewDecoder(b))
}

// persister writes a node's caches to its store — the node's half of
// matter.js ClientCacheBuffer (storage/client/ClientCacheBuffer.ts:21-174)
// and LocalWriter: with an interval, dirty caches are written by one timer
// per node in one pass; without, every change is written at once.
type persister struct {
	store Store
	// io is the context of the writes ([persister.storeIO]).
	io       context.Context
	nodeID   string
	interval time.Duration
	clock    clock.Clock
	log      *slog.Logger
	// image is the node's lock, which guards the caches.
	image sync.Locker
	// collect, set under the node's lock while a report is applied,
	// gathers the unbuffered writes for the job queue.
	collect *[]saveJob

	// flushMu serialises the flushes, snapshot and store writes together,
	// so an older flush cannot land after a newer one — matter.js runs
	// every flush through one mutex (ClientCacheBuffer.ts:24, :79-80,
	// :174-175) (W4-ctlim-06). It is taken before the node's lock.
	flushMu sync.Mutex
	// mu guards dirty, flushing, stopped and timer.
	mu      sync.Mutex
	dirty   []*cache
	timer   clock.Timer
	stopped bool
	// flushing counts the timer's flushes armed or running, so stop can
	// wait for one that is writing — matter.js serializes its flushes
	// through a mutex that close drains (ClientCacheBuffer.ts:94-101).
	flushing sync.WaitGroup
}

// saveJob is one unbuffered write, encoded under the node's lock.
// forgets is its cache's forgetVersion count when it was collected.
type saveJob struct {
	c       *cache
	values  map[datatype.AttributeID][]byte
	ver     *datatype.DataVersion
	forgets uint64
}

// save writes keys of c and its version now — or, while collect is set (a
// report applied), encodes them and collects the write for the node's job
// queue; a store error is logged,
// never raised (DatasourceCache.ts:297-303). The caller holds the node's
// lock.
func (p *persister) save(c *cache, keys []datatype.AttributeID) {
	values, err := c.encode(keys)
	if err != nil {
		p.log.Warn("matter.controller.client.store_write_failed", slog.Int("endpoint", int(c.ep)), slog.Uint64("cluster", uint64(c.cluster)), slog.Any("err", err))
		return
	}
	j := saveJob{c: c, values: values, ver: c.versionPtr(), forgets: c.forgets}
	if p.collect != nil {
		*p.collect = append(*p.collect, j)
		return
	}
	p.writeLocked([]saveJob{j})
}

// write performs collected writes in order under the node's lock, so an
// erase (which runs under it) cannot slip between a write's check and the
// store; a write of a cache erased since it was collected is skipped.
func (p *persister) write(jobs []saveJob) {
	if len(jobs) == 0 {
		return
	}
	p.image.Lock()
	defer p.image.Unlock()
	p.writeLocked(jobs)
}

// writeLocked is write; the caller holds the node's lock. A write whose
// cache forgot its version after the write was collected — an adoption of
// the other fabric filter between a subscription report's apply and its
// queued write — stores its values without the version: the version is the
// old filter's, which the store must not hold under the new one, and
// memory holds none either (review II, R2-P1-ctl-04). matter.js decides
// the version when its deferred job runs, not when the report arrived: the
// job sets it UNKNOWN when the epoch changed since the interaction began
// (ClientStructure.ts:690-696 at effbe2151) and applies values and version
// through the cache's externalSet (:717).
func (p *persister) writeLocked(jobs []saveJob) {
	for _, j := range jobs {
		if j.c.erased {
			continue
		}
		ver := j.ver
		if j.forgets != j.c.forgets {
			ver = nil
		}
		if err := p.store.Save(p.storeIO(), p.nodeID, j.c.ep, j.c.cluster, j.values, ver); err != nil {
			p.log.Warn("matter.controller.client.store_write_failed", slog.Int("endpoint", int(j.c.ep)), slog.Uint64("cluster", uint64(j.c.cluster)), slog.Any("err", err))
		}
	}
}

// encode is keys of c in stored form, nil for a deleted key.
func (c *cache) encode(keys []datatype.AttributeID) (map[datatype.AttributeID][]byte, error) {
	out := make(map[datatype.AttributeID][]byte, len(keys))
	for _, k := range keys {
		v, ok := c.values[k]
		if !ok {
			out[k] = nil
			continue
		}
		b, err := encodeValue(v)
		if err != nil {
			return nil, err
		}
		out[k] = b
	}
	return out, nil
}

// markDirty records a cache with unflushed changes and arms the flush timer
// (ClientCacheBuffer.markDirty, :64-66; the timer of #timerLoop,
// :159-173). The caller holds the node's lock.
func (p *persister) markDirty(c *cache) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.dirty, c) {
		p.dirty = append(p.dirty, c)
	}
	if p.timer == nil && !p.stopped {
		p.armLocked()
	}
}

// armLocked arms the flush timer and counts its flush. The caller holds
// mu.
func (p *persister) armLocked() {
	p.flushing.Add(1)
	p.timer = p.clock.AfterFunc(p.interval, func() {
		defer p.flushing.Done()
		p.flush()
	})
}

// flushJob is one cache's flush.
type flushJob struct {
	c       *cache
	keys    []datatype.AttributeID
	version bool
	values  map[datatype.AttributeID][]byte
	ver     *datatype.DataVersion
}

// flush writes every dirty cache in one pass — #doFlush
// (ClientCacheBuffer.ts:103-153) with DatasourceCache.flush (:243-306): a
// cache that fails keeps its dirty keys and is retried next cycle
// (:297-303, ClientCacheBuffer.ts:122-130).
func (p *persister) flush() {
	p.flushMu.Lock()
	defer p.flushMu.Unlock()
	p.image.Lock()
	p.mu.Lock()
	snapshot := p.dirty
	p.dirty = nil
	// A direct flush takes the armed timer's work: the timer stops, so no
	// second timer is armed next to it (the timer's own flush finds its
	// timer fired and Stop false).
	if p.timer != nil && p.timer.Stop() {
		p.flushing.Done()
	}
	p.timer = nil
	p.mu.Unlock()
	var jobs []flushJob
	for _, c := range snapshot {
		if c.erased || (len(c.dirty) == 0 && !c.versionDirty) {
			continue
		}
		job := flushJob{c: c, keys: slices.Sorted(maps.Keys(c.dirty)), version: c.versionDirty, ver: c.versionPtr()}
		values, err := c.encode(job.keys)
		if err != nil {
			p.log.Warn("matter.controller.client.store_write_failed", slog.Int("endpoint", int(c.ep)), slog.Uint64("cluster", uint64(c.cluster)), slog.Any("err", err))
			continue
		}
		job.values = values
		clear(c.dirty)
		c.versionDirty = false
		jobs = append(jobs, job)
	}
	p.image.Unlock()

	var failed []flushJob
	for _, j := range jobs {
		if err := p.store.Save(p.storeIO(), p.nodeID, j.c.ep, j.c.cluster, j.values, j.ver); err != nil {
			p.log.Warn("matter.controller.client.store_flush_failed", slog.Int("endpoint", int(j.c.ep)), slog.Uint64("cluster", uint64(j.c.cluster)), slog.Any("err", err))
			failed = append(failed, j)
		}
	}
	if len(jobs) == 0 {
		return
	}
	p.image.Lock()
	defer p.image.Unlock()
	// The writes ran without the node's lock: a structural change applied
	// meanwhile erased a cluster or an endpoint from the store under it,
	// and a write above put the erased cluster's rows back. Each such
	// cluster is erased again here, still under flushMu, so the next load
	// finds no cluster the peer no longer has. A module rule (review II,
	// R2-P6-store-2307; Fable fact note fable-6b-w2 G1): matter.js's flush
	// tests the cache's erased mark at its entry only
	// (packages/node/src/storage/client/DatasourceCache.ts:383 at
	// effbe2151). A stop between a write and this erase still leaves the
	// rows.
	for _, j := range jobs {
		if !j.c.erased {
			continue
		}
		if err := p.store.EraseCluster(p.storeIO(), p.nodeID, j.c.ep, j.c.cluster); err != nil {
			p.log.Warn("matter.controller.client.store_erase_failed", slog.Int("endpoint", int(j.c.ep)), slog.Uint64("cluster", uint64(j.c.cluster)), slog.Any("err", err))
		}
	}
	for _, j := range failed {
		if j.c.erased {
			continue
		}
		for _, k := range j.keys {
			j.c.dirty[k] = struct{}{}
		}
		j.c.versionDirty = j.c.versionDirty || j.version
		p.markDirty(j.c)
	}
}

// remove drops a cache from the dirty set (ClientCacheBuffer.removeDirty,
// :71-73). The caller holds the node's lock.
func (p *persister) remove(c *cache) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dirty = slices.DeleteFunc(p.dirty, func(x *cache) bool { return x == c })
}

// stop halts the timer, waits for a flush the timer already started and
// flushes what is dirty (ClientCacheBuffer.close, :94-101: the timer loop
// is awaited, then the final flush drains the mutex); restart re-arms on
// the next change. Without the wait a flush that had left the node's lock
// for its writes landed after the erase that followed stop, and the
// erased node was back in the store.
func (p *persister) stop() {
	p.halt()
	p.flushing.Wait()
	p.flush()
}

// halt stops the flush timer and arms none until restart; it neither
// waits nor writes. A flush the timer already started runs to its end,
// and a flush that fails from here on leaves its caches dirty without a
// retry: a stopped node writes to its store only when it is asked to
// (the final flush, a restart).
func (p *persister) halt() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = true
	if p.timer != nil {
		if p.timer.Stop() {
			p.flushing.Done()
		}
		p.timer = nil
	}
}

// restart lets changes arm the timer again.
func (p *persister) restart() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = false
	if len(p.dirty) > 0 && p.timer == nil && p.interval > 0 {
		p.armLocked()
	}
}
