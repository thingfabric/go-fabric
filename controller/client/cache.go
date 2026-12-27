// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/storage/client/DatasourceCache.ts (matter.js) — pin lifts are followed function by function.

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
// (packages/node/src/storage/client/DatasourceCache.ts at 2fc8945be) without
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
	// Datasource.UNKNOWN_VERSION (DatasourceCache.ts:87-88).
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

// newCache is a cache seeded with stored values (DatasourceCache.ts:78-89).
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
// and its #settle and #apply (DatasourceCache.ts:161-235): a nil value deletes the
// key (EndpointStore.ts:86-87), a version replaces the cluster's
// (DatasourceCache.ts:191-194); buffered, the keys are marked dirty and the node's flusher
// armed (DatasourceCache.ts:198-204), else the write of them is returned, for
// the caller to add ([persister.addLocked]).
func (c *cache) externalSet(values map[datatype.AttributeID]*spec.Node, version *datatype.DataVersion) []saveJob {
	if c.erased {
		return nil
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
		return nil
	}
	return c.save(slices.Collect(maps.Keys(values)))
}

// externalSetUnversioned is externalSet with the version set unknown —
// #applyUpdates' UNKNOWN_VERSION (ClientStructure.ts:692-696 at 2fc8945be).
func (c *cache) externalSetUnversioned(values map[datatype.AttributeID]*spec.Node) []saveJob {
	if c.erased {
		return nil
	}
	c.hasVersion = false
	c.versionDirty = c.p.interval > 0
	return c.externalSet(values, nil)
}

// forgetVersion makes the version unknown in memory and in the store, after
// the writes added before. Mirrors matter.js DatasourceCache.forgetVersion
// (packages/node/src/storage/client/DatasourceCache.ts:325-339 at
// 2fc8945be). The caller holds the node's lock.
func (c *cache) forgetVersion() *storeWrite {
	if c.erased {
		return nil
	}
	c.hasVersion, c.versionDirty = false, false
	c.forgets++
	return c.p.writes.add(func(io context.Context) error {
		return c.p.store.Save(io, c.p.nodeID, c.ep, c.cluster, map[datatype.AttributeID][]byte{}, nil)
	})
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
// (DatasourceCache.ts:348-353).
func (c *cache) discard() {
	c.erased = true
	clear(c.dirty)
	c.versionDirty = false
	c.p.remove(c)
}

// erase disables the cache and erases its cluster from the store
// (DatasourceCache.ts:358-361 at 2fc8945be).
func (c *cache) erase() {
	c.discard()
	c.p.eraseCluster(c.ep, c.cluster)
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

// decodeReported reads a stored value of the image. It is what the node once
// reported, so it is read as a report's value is ([spec.InReport]).
func decodeReported(b []byte) (spec.Node, error) {
	n, err := decodeValue(b)
	if err != nil {
		return spec.Node{}, err
	}
	return spec.Received(n, spec.InReport), nil
}

// persister writes a node's caches to its store — the node's half of
// matter.js ClientCacheBuffer (storage/client/ClientCacheBuffer.ts:21-174)
// and LocalWriter: with an interval, dirty caches are written by one timer
// per node in one pass; without, every change is written at once.
type persister struct {
	store    Store
	nodeID   string
	interval time.Duration
	clock    clock.Clock
	log      *slog.Logger
	// writes are the node's store writes, the image's and its entries'.
	writes storeWrites
	// image is the node's lock, which guards the caches.
	image sync.Locker

	// mu guards dirty, stopped and timer.
	mu      sync.Mutex
	dirty   []*cache
	timer   clock.Timer
	stopped bool
	// flushing: a flush waits for its writes. What gets dirty meanwhile is
	// written by the next one, which starts when they ended: a store that
	// hangs has one flush waiting, however long. again asks for it at once.
	flushing, again bool
}

// saveJob is one unbuffered write, encoded under the node's lock.
// forgets is its cache's forgetVersion count when it was collected.
type saveJob struct {
	c       *cache
	values  map[datatype.AttributeID][]byte
	ver     *datatype.DataVersion
	forgets uint64
}

// save is the write of the keys and the version, none when they do not encode,
// which is logged (the persist of DatasourceCache.ts:206-213). The caller
// holds the node's lock.
func (c *cache) save(keys []datatype.AttributeID) []saveJob {
	values, err := c.encode(keys)
	if err != nil {
		c.p.log.Warn("matter.controller.client.store_write_failed", slog.Int("endpoint", int(c.ep)), slog.Uint64("cluster", uint64(c.cluster)), slog.Any("err", err))
		return nil
	}
	return []saveJob{{c: c, values: values, ver: c.versionPtr(), forgets: c.forgets}}
}

// write adds collected writes in their order and returns once they are done,
// and with them what the report erased before; a write of a cache erased
// since it was collected is skipped.
func (p *persister) write(jobs []saveJob) {
	p.image.Lock()
	p.addLocked(jobs)
	p.image.Unlock()
	_ = p.writes.drain(context.Background())
}

// addLocked adds the writes of jobs; the caller holds the node's lock. A write whose
// cache forgot its version after the write was collected — an adoption of
// the other fabric filter between a subscription report's apply and its
// queued write — stores its values without the version: the version is the
// old filter's, which the store must not hold under the new one, and
// memory holds none either. matter.js decides the version when its deferred job
// runs, not when the report arrived: the job sets it UNKNOWN when the epoch changed
// since the interaction began (ClientStructure.ts:690-696 at 2fc8945be) and applies
// values and version through the cache's externalSet (:717).
func (p *persister) addLocked(jobs []saveJob) {
	for _, j := range jobs {
		if j.c.erased {
			continue
		}
		ver := j.ver
		if j.forgets != j.c.forgets {
			ver = nil
		}
		p.writes.add(func(io context.Context) error {
			err := p.store.Save(io, p.nodeID, j.c.ep, j.c.cluster, j.values, ver)
			if err != nil {
				p.log.Warn("matter.controller.client.store_write_failed", slog.Int("endpoint", int(j.c.ep)), slog.Uint64("cluster", uint64(j.c.cluster)), slog.Any("err", err))
			}
			return err
		})
	}
}

// eraseCluster adds the erase of a cluster's rows; a failure is logged. The
// caller holds the node's lock.
func (p *persister) eraseCluster(ep datatype.EndpointNumber, id datatype.ClusterID) {
	p.writes.add(func(io context.Context) error {
		err := p.store.EraseCluster(io, p.nodeID, ep, id)
		if err != nil {
			p.log.Warn("matter.controller.client.store_erase_failed", slog.Int("endpoint", int(ep)), slog.Uint64("cluster", uint64(id)), slog.Any("err", err))
		}
		return err
	})
}

// eraseEndpoint is eraseCluster for a whole endpoint.
func (p *persister) eraseEndpoint(ep datatype.EndpointNumber) {
	p.writes.add(func(io context.Context) error {
		err := p.store.EraseEndpoint(io, p.nodeID, ep)
		if err != nil {
			p.log.Warn("matter.controller.client.store_erase_failed", slog.Int("endpoint", int(ep)), slog.Any("err", err))
		}
		return err
	})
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
// (ClientCacheBuffer.ts:64-66, the timer of ClientCacheBuffer.ts:166-180). The caller holds the node's lock.
func (p *persister) markDirty(c *cache) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.dirty, c) {
		p.dirty = append(p.dirty, c)
	}
	if p.timer == nil && !p.stopped && !p.flushing {
		p.armLocked()
	}
}

// armLocked arms the flush timer. The caller holds mu.
func (p *persister) armLocked() {
	p.timer = p.clock.AfterFunc(p.interval, p.flush)
}

// flushJob is one cache's flush.
type flushJob struct {
	c       *cache
	keys    []datatype.AttributeID
	version bool
	values  map[datatype.AttributeID][]byte
	ver     *datatype.DataVersion
}

// flush writes every dirty cache in one pass and returns once that is done
// (ClientCacheBuffer.ts:110-160 at 2fc8945be). Beside another flush it leaves
// the work to that one and waits for the writes under way.
func (p *persister) flush() {
	p.mu.Lock()
	if p.flushing {
		p.again = true
		p.mu.Unlock()
		_ = p.writes.drain(context.Background())
		return
	}
	p.flushing = true
	p.mu.Unlock()
	for more := true; more; {
		p.addFlush()
		_ = p.writes.drain(context.Background())
		p.mu.Lock()
		more, p.again = p.again, false
		if !more {
			p.flushing = false
			if len(p.dirty) > 0 && p.timer == nil && !p.stopped && p.interval > 0 {
				p.armLocked()
			}
		}
		p.mu.Unlock()
	}
}

// addFlush adds the writes of a flush (DatasourceCache.ts:382-445 at
// 2fc8945be): a cache whose write fails keeps its dirty keys for the next
// one (ClientCacheBuffer.ts:129-137). The writes take their place
// under the node's lock, so an older flush lands before a newer one, and
// the erase of a cluster behind the flush that still wrote it.
func (p *persister) addFlush() {
	p.image.Lock()
	defer p.image.Unlock()
	p.mu.Lock()
	snapshot := p.dirty
	p.dirty = nil
	// A direct flush takes the armed timer's work: the timer stops, so no
	// second timer is armed next to it.
	if p.timer != nil {
		p.timer.Stop()
	}
	p.timer = nil
	p.mu.Unlock()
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
		p.writes.add(func(io context.Context) error { return p.writeFlush(io, job) })
	}
}

// writeFlush writes one cache's flush, which is dirty again when the store
// refuses it.
func (p *persister) writeFlush(io context.Context, j flushJob) error {
	err := p.store.Save(io, p.nodeID, j.c.ep, j.c.cluster, j.values, j.ver)
	if err == nil {
		return nil
	}
	p.log.Warn("matter.controller.client.store_flush_failed", slog.Int("endpoint", int(j.c.ep)), slog.Uint64("cluster", uint64(j.c.cluster)), slog.Any("err", err))
	p.image.Lock()
	defer p.image.Unlock()
	if j.c.erased {
		return err
	}
	for _, k := range j.keys {
		j.c.dirty[k] = struct{}{}
	}
	j.c.versionDirty = j.c.versionDirty || j.version
	p.markDirty(j.c)
	return err
}

// remove drops a cache from the dirty set (ClientCacheBuffer.ts:71-73). The caller holds the node's lock.
func (p *persister) remove(c *cache) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dirty = slices.DeleteFunc(p.dirty, func(x *cache) bool { return x == c })
}

// stop halts the timer, flushes what is dirty and waits within ctx for the
// node's writes to end (ClientCacheBuffer.ts:101-108); restart re-arms
// on the next change. When ctx ends first the writes go on.
func (p *persister) stop(ctx context.Context) error {
	p.halt()
	p.addFlush()
	return p.writes.drain(ctx)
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
		p.timer.Stop()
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
