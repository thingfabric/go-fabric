// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/store"
)

// Endpoint-number reservation per stable key (brief CK §2).
//
// matter.js reserves an endpoint number per endpoint store: "Each number
// is reserved for one store. An installed endpoint keeps its number"
// (packages/node/src/storage/server/ServerEndpointStores.ts:20-22 at
// effbe2151), a closed endpoint keeps its reservation
// (packages/node/src/node/server/ServerEndpointInitializer.ts:67-69), an
// endpoint that returns gets its stored number back
// (ServerEndpointStores.ts:117-123), and only an erased store frees it
// (ServerEndpointInitializer.ts:59-65 eraseDescendant →
// eraseStoreForEndpoint). Aggregator.Remove is the close, Aggregator.Forget
// the erase: a removed key keeps its record in the endpoint store, and a
// reservation in the settings table names the keys of its tree, so a
// Forget of the removed key erases its parts' numbers too.

// endpointReservedKeyRoot prefixes the reservation of one stable key; its
// value is the JSON list of every stable key of the removed endpoint's
// tree (the endpoint first, then its parts). A key that holds none has no
// row; a row an earlier release blanked to "" reads as none too.
const endpointReservedKeyRoot = "endpoint_number_reserved."

// reservationTree is the stable keys of spec and its parts, depth first;
// a part without a key has no number to keep and is skipped.
func reservationTree(spec EndpointSpec) []string {
	var out []string
	var walk func(s *EndpointSpec)
	walk = func(s *EndpointSpec) {
		if k, ok := keyString(s.StableKey); ok {
			out = append(out, k)
		}
		for i := range s.Parts {
			walk(&s.Parts[i])
		}
	}
	walk(&spec)
	return out
}

// reservedTree returns the tree a reservation of key holds, nil for none.
func (p persisted) reservedTree(ctx context.Context, key string) ([]string, error) {
	v, ok, err := p.st.GetSetting(ctx, store.Setting(endpointReservedKeyRoot+key))
	if err != nil || !ok || v == "" {
		return nil, err
	}
	var tree []string
	if err := json.Unmarshal([]byte(v), &tree); err != nil {
		return nil, fmt.Errorf("node: endpoint reservation of %q: %w", key, err)
	}
	return tree, nil
}

// reserve records tree's reservation under each of its keys.
func (p persisted) reserve(ctx context.Context, tree []string) error {
	if len(tree) == 0 {
		return nil
	}
	v, err := json.Marshal(tree)
	if err != nil {
		return err
	}
	var errs []error
	for _, k := range tree {
		errs = append(errs, p.st.SetSetting(ctx, store.Setting(endpointReservedKeyRoot+k), string(v)))
	}
	return errors.Join(errs...)
}

// reserveUnder records tree's reservation under key alone.
func (p persisted) reserveUnder(ctx context.Context, key string, tree []string) error {
	v, err := json.Marshal(tree)
	if err != nil {
		return err
	}
	return p.st.SetSetting(ctx, store.Setting(endpointReservedKeyRoot+key), string(v))
}

// release drops the reservation key holds, under every key of its tree.
func (p persisted) release(ctx context.Context, key string) error {
	tree, err := p.reservedTree(ctx, key)
	if err != nil || tree == nil {
		return err
	}
	keys := make([]string, len(tree))
	for i, k := range tree {
		keys[i] = endpointReservedKeyRoot + k
	}
	// Deleted, not blanked, in one write over the tree: matter.js deletes
	// rather than blanks — erase clears the store
	// (packages/node/src/storage/EndpointStore.ts:149-151, erase() →
	// storage.clearAll(), reached through ServerEndpointStore.ts:114-122)
	// and a store that loses its number deletes the number key
	// (ServerEndpointStore.ts:92-95), all at effbe2151 — and a blanked row
	// would stay in the table for every key ever reserved. release also
	// runs for a returning key (Batch's opRelease), where matter.js has no
	// counterpart row: the row is this module's own construct
	// (notes/parity/by_design.md BD-Matter-EndpointReservation-InSettings).
	return p.st.DeleteSettings(ctx, settingKeys(keys)...)
}

// reservationOp is one change a [Batch] makes to the reservations, applied
// in call order once fn returned: reserve a removed endpoint's tree,
// release a re-added key's reservation, or erase a forgotten key's
// stored numbers.
type reservationOp struct {
	kind reservationKind
	key  string
	// tree is the removed endpoint's keys; for a forgotten key, the tree
	// the store reserved for it at the call and, when the set held it,
	// the dropped endpoint's keys (decision 576); nil for a release.
	tree []string
	// join reserves tree joined with the tree the store reserves for key
	// already, rather than in its place: an undone Add keeps both
	// (refuseLateCollisionsLocked). When that tree cannot be read, tree
	// is reserved alone and the read's error returned.
	join bool
	// keyOnly records the reservation under key alone, not under every
	// key of tree: the parts of an undone Replace reserved under a key
	// the set serves (refuseLateCollisionsLocked), whose Forget by name
	// must not reach the served endpoint's tree.
	keyOnly bool
	// origins are the [Batch] calls the op comes from: its store errors
	// are theirs ([BatchCallError]); none for an erasure a batch whose
	// reassembly failed left to a later one.
	origins []callOrigin
	// marked is the forget in progress recorded for a parked erasure
	// ([Aggregator.leave]), cleared once the erasure ran.
	marked *pendingForget
}

type reservationKind uint8

const (
	opReserve reservationKind = iota
	opRelease
	opErase
)

// applyReservations runs ops in order. keep are the keys an erasure leaves
// the endpoint record of ([Aggregator.erase]). An op's errors are its
// calls', recorded in calls as of an applied change; it returns the
// errors of the ops of no call.
func (a *Aggregator) applyReservations(ctx context.Context, ops []reservationOp, keep []string, calls *callErrors) error {
	var unowned []error
	for _, op := range ops {
		if err := a.applyReservation(ctx, op, keep); err != nil {
			unowned = append(unowned, calls.add(op.origins, true, fmt.Errorf("node: endpoint number reservation: %w", err)))
		}
	}
	return errors.Join(unowned...)
}

// applyReservation runs op; see [Aggregator.applyReservations].
func (a *Aggregator) applyReservation(ctx context.Context, op reservationOp, keep []string) error {
	p := a.n.persisted
	switch op.kind {
	case opReserve:
		tree := slices.Clone(op.tree)
		var readErr error
		if op.join {
			// A prior reservation that cannot be read is not joined,
			// but the op's own tree is still reserved and the error
			// returned: a failed read must not lose the reservation
			// the op exists to write, or a later Forget of the key
			// reaches the key alone (gate c-B1 of R5-store-5205).
			var prior []string
			prior, readErr = p.reservedTree(ctx, op.key)
			for _, k := range prior {
				if !slices.Contains(tree, k) {
					tree = append(tree, k)
				}
			}
		}
		if op.keyOnly {
			return errors.Join(readErr, p.reserveUnder(ctx, op.key, tree))
		}
		return errors.Join(readErr, p.reserve(ctx, tree))
	case opRelease:
		// A returning key is no longer forgotten: a forget left half
		// done for it must not erase it at the next New.
		return errors.Join(p.release(ctx, op.key), a.cancelForget(ctx, op.key))
	case opErase:
		if err := a.erase(ctx, op, keep); err != nil {
			return err
		}
		if op.marked != nil {
			return a.clearForget(ctx, *op.marked)
		}
	}
	return nil
}

// erase frees every stored number of a forgotten key: its reservation's
// tree, the tree it had in the set, and the key itself. The nonvolatile
// persister lets go of the servers it met at those keys and erases the
// nonvolatile values and UserLabel lists stored for them. The endpoint
// records of keep stay: a served endpoint the batch held back keeps its
// number across the erasure (review II, R3-store-3702, decision 560).
//
// A Forget is several store writes. Before the first, the keys are
// recorded as a forget in progress (forgetPendingKey); the record goes
// once every write landed, and the next New finishes a forget that a
// refused write or a crash left half done ([Aggregator.finishForgets]), so
// a key's number never survives its values and reservation (review II,
// R2-P6-store-2406). A store that refuses the record changes nothing.
// The record carries the keys of keep among keys, so a forget a crash
// left half done spares the held endpoint's record too and the endpoint
// keeps its number across the restart (decision 568).
func (a *Aggregator) erase(ctx context.Context, op reservationOp, keep []string) error {
	f, err := a.forgetRecord(ctx, op, keep)
	if err != nil {
		return err
	}
	if err := a.markForget(ctx, f, true); err != nil {
		return err
	}
	return a.forgetKeys(ctx, f.Keys, f.Keep)
}

// forgetRecord is the forget in progress an erasure of op records: the
// keys it erases — op's key, its tree and the tree the store reserves for
// it — and those of keep among them.
func (a *Aggregator) forgetRecord(ctx context.Context, op reservationOp, keep []string) (pendingForget, error) {
	reserved, err := a.n.persisted.reservedTree(ctx, op.key)
	if err != nil {
		return pendingForget{}, err
	}
	keys := slices.Compact(slices.Sorted(slices.Values(slices.Concat([]string{op.key}, op.tree, reserved))))
	kept := slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return !slices.Contains(keep, k) })
	return pendingForget{Keys: keys, Keep: kept}, nil
}

// clearForget drops the record of a parked erasure that ran (f, as
// [Aggregator.leave] recorded it): every forget in progress whose keys
// are among f's — [Aggregator.cancelForget] may have taken keys added
// again out of it since, and the erasure that ran erased the rest or
// spared what the set serves.
func (a *Aggregator) clearForget(ctx context.Context, f pendingForget) error {
	a.forgetMu.Lock()
	defer a.forgetMu.Unlock()
	pending, err := a.n.persisted.pendingForgets(ctx)
	if err != nil || len(pending) == 0 {
		return err
	}
	kept := slices.DeleteFunc(slices.Clone(pending), func(p pendingForget) bool {
		return !slices.ContainsFunc(p.Keys, func(k string) bool { return !slices.Contains(f.Keys, k) })
	})
	if len(kept) == len(pending) {
		return nil
	}
	return a.storeForgets(ctx, kept)
}

// forgetKeys is erase's writes for keys, recorded as a forget in progress:
// the reservations released, the values erased, the endpoint records
// removed but those of keep — and then the record of the forget. A refused
// release leaves the records, as before, for the forget's next run.
func (a *Aggregator) forgetKeys(ctx context.Context, keys, keep []string) error {
	var errs []error
	for _, k := range keys {
		if err := a.n.persisted.release(ctx, k); err != nil {
			errs = append(errs, err)
		}
	}
	released := len(errs) == 0
	gone := slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return slices.Contains(keep, k) })
	errs = append(errs, a.n.nonVolatile.forget(ctx, keys), a.n.dropTLSShares(ctx, gone))
	if released {
		errs = append(errs, a.removeRecords(ctx, "", gone))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return a.markForget(ctx, pendingForget{Keys: keys}, false)
}

// finishForgets runs again every forget a refused write or a crash left
// half done (erase), at New, before the host adds anything.
func (a *Aggregator) finishForgets(ctx context.Context) error {
	pending, err := a.n.persisted.pendingForgets(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range pending {
		errs = append(errs, a.forgetKeys(ctx, f.Keys, f.Keep))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("node: finish a forget: %w", err)
	}
	return nil
}

// forgetPendingKey is the setting the forgets in progress are recorded
// under: a JSON list with one element per forget. An element is the
// forget's key list, or — when the forget keeps the endpoint records of
// some of them — an object {"keys": [...], "keep": [...]} (decision 568).
// The bare list is the format before keep: a record written then reads
// as before, and a forget that keeps nothing is still written in it.
const forgetPendingKey = "aggregator.forget_pending"

// pendingForget is one forget in progress: the keys it erases and, of
// them, the keys whose endpoint records it leaves ([Aggregator.erase]).
type pendingForget struct {
	Keys []string `json:"keys"`
	Keep []string `json:"keep,omitempty"`
}

// MarshalJSON writes a forget that keeps nothing as the bare key list.
func (f pendingForget) MarshalJSON() ([]byte, error) {
	if len(f.Keep) == 0 {
		return json.Marshal(f.Keys)
	}
	type object pendingForget
	return json.Marshal(object(f))
}

// UnmarshalJSON reads both element forms of forgetPendingKey.
func (f *pendingForget) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &f.Keys); err == nil {
		f.Keep = nil
		return nil
	}
	type object pendingForget
	var o object
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	*f = pendingForget(o)
	return nil
}

// pendingForgets returns the forgets in progress.
func (p persisted) pendingForgets(ctx context.Context) ([]pendingForget, error) {
	v, ok, err := p.st.GetSetting(ctx, store.Setting(forgetPendingKey))
	if err != nil {
		return nil, fmt.Errorf("node: load %s: %w", forgetPendingKey, err)
	}
	if !ok || v == "" {
		return nil, nil
	}
	var pending []pendingForget
	if err := json.Unmarshal([]byte(v), &pending); err != nil {
		return nil, fmt.Errorf("node: %s: %w", forgetPendingKey, err)
	}
	return pending, nil
}

// cancelForget drops key from every forget in progress (and a forget left
// with no key): a key added again after a forget that did not finish is
// the new device's, and the next New finishing that forget must not erase
// it (review II, R2-P6-store-2406, coordinator decision on facade Q3).
func (a *Aggregator) cancelForget(ctx context.Context, key string) error {
	a.forgetMu.Lock()
	defer a.forgetMu.Unlock()
	pending, err := a.n.persisted.pendingForgets(ctx)
	if err != nil || len(pending) == 0 {
		return err
	}
	changed := false
	kept := pending[:0]
	for _, f := range pending {
		if i := slices.Index(f.Keys, key); i >= 0 {
			f.Keys = slices.Delete(slices.Clone(f.Keys), i, i+1)
			f.Keep = slices.DeleteFunc(slices.Clone(f.Keep), func(k string) bool { return k == key })
			changed = true
		}
		if len(f.Keys) > 0 {
			kept = append(kept, f)
		}
	}
	if !changed {
		return nil
	}
	return a.storeForgets(ctx, kept)
}

// storeForgets writes the forgets in progress; a.forgetMu is held.
func (a *Aggregator) storeForgets(ctx context.Context, pending []pendingForget) error {
	v := ""
	if len(pending) > 0 {
		b, err := json.Marshal(pending)
		if err != nil {
			return err
		}
		v = string(b)
	}
	return a.n.persisted.st.SetSetting(ctx, store.Setting(forgetPendingKey), v)
}

// markForget records f as a forget in progress (on) or done (off), a
// forget known by its keys; the record is read and written under
// a.forgetMu.
func (a *Aggregator) markForget(ctx context.Context, f pendingForget, on bool) error {
	a.forgetMu.Lock()
	defer a.forgetMu.Unlock()
	p := a.n.persisted
	pending, err := p.pendingForgets(ctx)
	if err != nil {
		return err
	}
	pending = slices.DeleteFunc(pending, func(p pendingForget) bool { return slices.Equal(p.Keys, f.Keys) })
	if on {
		pending = append(pending, f)
	}
	return a.storeForgets(ctx, pending)
}

// removeRecords deletes the endpoint store's records of scope ("" is
// every scope) whose key is one of keys.
func (a *Aggregator) removeRecords(ctx context.Context, scope string, keys []string) error {
	eps := a.n.store.Endpoints
	if eps == nil {
		return nil
	}
	recs, err := eps.ListEndpoints(ctx, scope)
	if err != nil {
		return err
	}
	var errs []error
	for _, rec := range recs {
		if rec.Key != nil && slices.Contains(keys, rec.Key.String()) {
			errs = append(errs, eps.RemoveEndpoint(ctx, rec.Key))
		}
	}
	return errors.Join(errs...)
}

// eraseScope frees every number stored for a retired scope: the
// reservations of its stored identities, then the identities themselves.
func (a *Aggregator) eraseScope(ctx context.Context, scope string) error {
	eps := a.n.store.Endpoints
	if eps == nil {
		return nil
	}
	recs, err := eps.ListEndpoints(ctx, scope)
	if err != nil {
		return fmt.Errorf("node: retire %s: %w", scope, err)
	}
	var errs []error
	for _, rec := range recs {
		if rec.Key == nil {
			continue
		}
		if err := a.n.persisted.release(ctx, rec.Key.String()); err != nil {
			errs = append(errs, err)
		}
		errs = append(errs, a.n.dropTLSShares(ctx, []string{rec.Key.String()}), eps.RemoveEndpoint(ctx, rec.Key))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("node: retire %s: %w", scope, err)
	}
	return nil
}

// Forget removes the endpoint with key from the default partition if it
// holds it, and frees the endpoint numbers stored for key and for the
// parts it had: a later Add of key gets a fresh number, as a new device
// would. It erases what the node stored for those keys' servers too — the
// nonvolatile attribute values the module holds and the UserLabel lists —
// so the later Add starts from its declaration. It is the counterpart of
// [Aggregator.Remove], which keeps them — matter.js's `delete()` beside
// `close()` (endpoint/Endpoint.ts:961-966, `erase()` :953-956, `close()`
// :998-1007 at effbe2151; ServerEndpointInitializer.ts:59-65
// eraseDescendant). A key no partition holds and nothing is stored for is
// no error; a key another partition holds is [ErrUnknownKey], and so is a
// part key another endpoint, of any partition, serves: the part is that
// endpoint's, and a Forget of it changes nothing (decision 567; in a
// [Batch] judged against the batch's end state, decision 585). A key
// the specification level withheld loses its withheld record in
// [Node.Surface].
func (a *Aggregator) Forget(ctx context.Context, key device.SourceKey) error {
	return a.Partition(Scope).Forget(ctx, key)
}

// Forget forgets key in the partition; see [Aggregator.Forget].
func (p *Partition) Forget(ctx context.Context, key device.SourceKey) error {
	return p.Batch(ctx, func(b *Batch) error { return b.Forget(key) })
}

// RetainedEndpoint is one key [Partition.Retained] lists: a stable key
// that holds a stored endpoint number and no served endpoint.
type RetainedEndpoint struct {
	// Key is the stable key the number is stored under, as the endpoint
	// store decodes it: a store without a key decoder returns an
	// [endpoint.StringKey] (endpoint/sqlitestore without its
	// WithKeyDecoder option), which never equals a host's own key
	// type as an interface value. Compare it by Key.String(). A host keys
	// on it: [Aggregator.Forget] takes it.
	Key device.SourceKey
	// EndpointID is the number stored for Key. It is informational: an
	// Add of Key gets it back, a Forget of Key (or of the endpoint whose
	// part Key was) frees it, and the number then no longer names Key.
	EndpointID datatype.EndpointNumber
}

// Retained returns the keys of the default partition that hold a stored
// endpoint number and are served by no endpoint of the set, with their
// numbers; see [Partition.Retained].
//
// Retained is not [ErrReservedKey]: that refusal names the one key the
// Aggregator endpoint itself has ([AggregatorSurfaceKey]); a retained key
// is a device's key whose number the node keeps for its return.
func (a *Aggregator) Retained(ctx context.Context) ([]RetainedEndpoint, error) {
	return a.Partition(Scope).Retained(ctx)
}

// Retained returns the keys of the partition that hold a stored endpoint
// number and are served by no endpoint of the set — a key [Partition.Remove]
// dropped, a part key of such an endpoint, and after a restart every key
// stored in an earlier run and not added in this one — sorted by
// Key.String(), each with its number. A served endpoint's key and its
// parts' keys, in any partition, are not listed.
//
// It is the listing a host with a declarative topology needs after a
// restart, when it knows only this run's keys: apply the declaration's
// Adds first, then call Retained and forget every key the declaration does
// not name ([Aggregator.Forget], [Batch.Forget]); that frees the numbers
// nothing will claim again. The order matters: a Forget of a part key that
// is still under a reservation frees its parent's whole reserved tree, so
// a Forget before the Add of a parent re-declared with fewer parts would
// cost the parent its number, while the Add releases the reservation and
// leaves the Forget only the part.
//
// matter.js has no such listing on its node or endpoint API: its holders
// map is private (packages/node/src/storage/server/ServerEndpointStores.ts:26
// at effbe2151). Its storage layer's public visit (ServerEndpointStore.ts:
// 59-64, reached through ServerNodeStore.endpointStores, ServerNodeStore.ts:
// 82-84, and storeForEndpoint, ServerEndpointStores.ts:191-197; the classes
// exported from packages/node/src/storage/index.ts:14-16) can walk the
// loaded stores with path and number, but nothing there says which are
// installed, and nothing erases one without an Endpoint that has an owner
// (ServerEndpointStores.ts:225-230). Listing is ahead of matter.js
// (notes/parity/by_design.md, Ahead of matter.js register). The listing reads the store, then the set: a key
// a concurrent Forget erased in between may still be listed, and its
// Forget is then a no-op.
func (p *Partition) Retained(ctx context.Context) ([]RetainedEndpoint, error) {
	eps := p.a.n.store.Endpoints
	if eps == nil {
		return nil, nil
	}
	recs, err := eps.ListEndpoints(ctx, p.scope)
	if err != nil {
		return nil, fmt.Errorf("node: retained endpoints of %s: %w", p.scope, err)
	}
	served := p.a.servedKeys()
	var out []RetainedEndpoint
	for _, rec := range recs {
		if rec.Key == nil {
			continue
		}
		if _, ok := served[rec.Key.String()]; ok {
			continue
		}
		out = append(out, RetainedEndpoint{Key: rec.Key, EndpointID: rec.EndpointID})
	}
	slices.SortFunc(out, func(x, y RetainedEndpoint) int { return strings.Compare(x.Key.String(), y.Key.String()) })
	return out, nil
}

// servedKeys are the keys every endpoint of the set serves, itself or as
// a part, in every partition.
func (a *Aggregator) servedKeys() map[string]struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	served := map[string]struct{}{}
	for _, part := range a.parts {
		for _, ep := range part.eps {
			entries := surfaceEntries(ep)
			for i := range entries {
				served[entries[i].key] = struct{}{}
			}
		}
	}
	return served
}

// Forget removes the endpoint with key from the batch's partition if it
// holds it and frees the numbers stored for key once fn returned; see
// [Aggregator.Forget]. Only a key another endpoint still serves is
// refused (decision 575, narrowing 567): a key of the forgotten device —
// its tree or its reservation's — that no endpoint serves any more may be
// taken by a different device the batch adds, before or after the
// Forget, and the erasure then spares that device's endpoint
// ([Aggregator.servedInErasure]); the forgotten device added again starts
// new with its parts. A Forget of a key another endpoint serves is held
// and judged once fn returned: refused with [ErrUnknownKey], from
// [Partition.Batch], only if another endpoint still serves it ([Batch],
// decision 585).
func (b *Batch) Forget(key device.SourceKey) error {
	if b.isDone() {
		return ErrBatchDone
	}
	if key == nil {
		return ErrNoStableKey
	}
	k := key.String()
	a := b.a
	reserved, err := a.n.persisted.reservedTree(b.ctx, k)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if b.done {
		return ErrBatchDone
	}
	origins := b.nextOrigin(BatchForget, key)
	part, i := a.findLocked(k)
	if part != nil && part.scope != b.scope {
		return fmt.Errorf("%w: %s", ErrUnknownKey, key)
	}
	var removed Endpoint
	if part != nil {
		removed = part.eps[i]
	}
	// A part key another endpoint serves is that endpoint's (review II,
	// R3-store-3702 edge, decision 567) — judged against the batch's end
	// state: held, and refused after fn only if another endpoint still
	// serves it (decision 585), so a Remove or Forget of the owner before
	// or after gives the same outcome.
	if b.servesOtherLocked(k, removed) {
		b.pending = append(b.pending, pendingCall{kind: heldForget, seq: b.nextSeq(), origins: origins, key: k, reserved: reserved})
		return nil
	}
	b.forgetLocked(b.nextSeq(), origins, k, reserved, part, i)
	return nil
}

// commitForgetLocked judges a Forget the batch held against the set as
// it is: blocked ([ErrUnknownKey], blocked set) while another endpoint
// serves its key, refused for good when another partition holds it,
// applied as at its call otherwise; a.mu is held.
func (b *Batch) commitForgetLocked(t pendingCall) (blocked bool, err error) {
	a := b.a
	part, i := a.findLocked(t.key)
	if part != nil && part.scope != b.scope {
		return false, fmt.Errorf("%w: %s", ErrUnknownKey, t.key)
	}
	var removed Endpoint
	if part != nil {
		removed = part.eps[i]
	}
	if b.servesOtherLocked(t.key, removed) {
		return true, fmt.Errorf("%w: %s", ErrUnknownKey, t.key)
	}
	b.forgetLocked(t.seq, t.origins, t.key, t.reserved, part, i)
	return false, nil
}

// servesOtherLocked reports whether an endpoint of the set other than
// removed, and other than a device the batch's own Add put in the set,
// serves key, itself or as a part: a Forget of key is that endpoint's
// refusal (decision 567). A device the batch added keeps the key and
// starts new with it, as it would after a Forget before its Add
// (decision 582, fable-diff-g5g N2). a.mu is held.
func (b *Batch) servesOtherLocked(key string, removed Endpoint) bool {
	for _, p := range b.a.parts {
		for _, ep := range p.eps {
			if removed != nil && sameEndpoint(ep, removed) {
				continue
			}
			if k, err := keyOf(ep.Spec()); err == nil {
				if _, added := b.addedLocked(k, ep); added {
					continue
				}
			}
			entries := surfaceEntries(ep)
			for i := range entries {
				if entries[i].key == key {
					return true
				}
			}
		}
	}
	return false
}

// forgetLocked forgets k, a Forget made as the call numbered seq (from
// origins): the
// endpoint at i of part (nil: the set holds no k) is dropped, k's
// withheld record too, and its erasure is queued with reserved, the tree
// the store reserved for k; a.mu is held.
func (b *Batch) forgetLocked(seq int, origins []callOrigin, k string, reserved []string, part *partition, i int) {
	a := b.a
	var removed Endpoint
	if part != nil {
		if at, ok := b.addedLocked(k, part.eps[i]); ok && at > seq {
			// A held Forget judged after fn reaches a device the batch
			// added after it: the Forget came first, so the device stays
			// and starts new, as it would had the Forget applied at its
			// call (fable-diff-g5g N2).
			part = nil
		}
	}
	if part != nil {
		removed = part.eps[i]
		// A held Replace of k goes with the endpoint; a held Add of k
		// stays, judged after fn as if added after the Forget ([Batch],
		// decision 585).
		b.dropPendingLocked(k, heldReplace)
		b.dropLocked(part, i, k)
	} else {
		// A held Add of k the set does not hold, made before the Forget
		// (decision 582), is dropped as an applied one would be.
		b.dropPendingBeforeLocked(k, heldAdd, seq)
	}
	// A device the level withheld has no endpoint and no number, only
	// its record in the surface report; Forget drops that too.
	a.n.dropWithheld(k)
	// The erasure reads the reservation again after fn, but an Add of k
	// in the batch has released it by then: the tree reserved now is in
	// the op, so a device removed before the batch and added again in it
	// starts new with its parts too (Fable N2 of the G5c diff read,
	// decision 576).
	tree := slices.Clone(reserved)
	if removed != nil {
		tree = append(tree, reservationTree(removed.Spec())...)
	}
	op := reservationOp{kind: opErase, key: k, origins: origins}
	if len(tree) > 0 {
		op.tree = slices.Compact(slices.Sorted(slices.Values(tree)))
	}
	b.ops = append(b.ops, op)
}

// splitErasures splits a batch's reservation ops into the ones applied
// before its reassembly and the erasures of forgotten keys applied after
// it ([Partition.Batch]).
func splitErasures(ops []reservationOp) (pre, erase []reservationOp) {
	for _, op := range ops {
		if op.kind == opErase {
			erase = append(erase, op)
			continue
		}
		pre = append(pre, op)
	}
	return pre, erase
}

// servedInErasure finds every endpoint the set serves, in any partition,
// that an erasure of the batch would reach: one whose own key or a part
// key lies in a forgotten key's erasure set (the key, its tree in the set,
// its reservation's tree — what [Aggregator.erase] erases). It does not
// matter how the endpoint came to serve the key — an Add or a Replace of
// this batch, an Add of an earlier call, another partition's endpoint:
// each is held out of the reassembly before the erasure and served again
// after it, as a forgotten key added again is, so the erasure never takes
// what an endpoint serves (review II, R2-C2-store-2401, R3-store-3702).
// held is their partitions and keys, for [Aggregator.holdBack]; cancel is
// the stable keys they serve inside an erasure set, for
// [Aggregator.cancelForget]; keep is cancel without the forgotten keys
// marked fresh, the keys whose endpoint records the erasure leaves, so a
// held endpoint is served again at the number it had (decision 560) while
// a forgotten key added again in the batch starts new, and every key of
// its endpoint's tree with it. It only reads the partition list: a
// partition retired meanwhile stays retired (R3-store-3701). Run after the
// batch's pre ops: a re-added key's release has then dropped the
// reservation it shared.
//
// run is the erasures to apply: an op whose reservation cannot be read is
// left out and its error returned, since the endpoints its erasure would
// reach cannot be known — its keys are neither held back nor erased, and
// the Forget can be made again (review II, R3-store-3703). That error is
// the Forget's, recorded in calls; err is such an error of no call.
//
// again are the parked erasures among those left out ([Aggregator.leave]):
// their forget in progress is recorded, so they are parked once more.
func (a *Aggregator) servedInErasure(ctx context.Context, erase []reservationOp, calls *callErrors) (erasurePlan, error) {
	if len(erase) == 0 {
		return erasurePlan{}, nil
	}
	var run, again []reservationOp
	var held []heldKey
	var cancel, keep []string
	forgotten := map[string]bool{}
	fresh := map[string]bool{}
	var errs []error
	for _, op := range erase {
		reserved, err := a.n.persisted.reservedTree(ctx, op.key)
		if err != nil {
			errs = append(errs, calls.add(op.origins, true, fmt.Errorf("node: the erasure of %q is skipped: %w", op.key, err)))
			if op.marked != nil {
				again = append(again, op)
			}
			continue
		}
		run = append(run, op)
		// No other endpoint serves a forgotten key when its Forget
		// runs (decisions 567, 575): served again, it is a new device.
		forgotten[op.key] = true
		fresh[op.key] = true
		for _, k := range op.tree {
			forgotten[k] = true
		}
		for _, k := range reserved {
			forgotten[k] = true
		}
	}
	a.mu.Lock()
	for _, part := range a.parts {
		for _, ep := range part.eps {
			spec := ep.Spec()
			key, err := keyOf(spec)
			if err != nil {
				continue
			}
			hit := false
			tree := reservationTree(spec)
			if fresh[key] {
				// A forgotten device the batch adds again starts new
				// with its parts: none of its keys keeps a record, so
				// a part is not served at the forgotten part's number
				// either (R3-store-3702 repair, decision 560).
				for _, k := range tree {
					fresh[k] = true
				}
			}
			for _, k := range tree {
				if forgotten[k] {
					hit = true
					if !slices.Contains(cancel, k) {
						cancel = append(cancel, k)
					}
				}
			}
			if hit {
				held = append(held, heldKey{scope: part.scope, key: key})
			}
		}
	}
	a.mu.Unlock()
	for _, k := range cancel {
		if !fresh[k] {
			keep = append(keep, k)
		}
	}
	return erasurePlan{run: run, again: again, held: held, cancel: cancel, keep: keep}, errors.Join(errs...)
}

// erasurePlan is what [Aggregator.servedInErasure] finds: the erasures
// to run and to park again, the endpoints to hold back, the keys to
// cancel and to keep.
type erasurePlan struct {
	run, again   []reservationOp
	held         []heldKey
	cancel, keep []string
}

// heldKey names an endpoint to hold back: its partition and its key.
type heldKey struct{ scope, key string }

// heldEndpoint is an endpoint [Aggregator.holdBack] took out of its
// partition: where it was and its device's detach.
type heldEndpoint struct {
	scope  string
	key    string
	at     int
	ep     Endpoint
	detach func()
}

// holdBack takes the endpoints keys names out of their partitions until
// the returned restore puts them back where they were; restore reports
// whether it put any back. A key another goroutine added meanwhile keeps
// that endpoint, and the held one is unbound; so is one whose partition
// was retired meanwhile — the retirement is not undone (R3-store-3701) —
// and on a stopped node nothing is put back (its Stop unbound every
// device it held, the held ones among them). nil restore for no key held.
func (a *Aggregator) holdBack(keys []heldKey) (restore func() bool) {
	if len(keys) == 0 {
		return nil
	}
	a.mu.Lock()
	var held []heldEndpoint
	for _, hk := range keys {
		part := a.findPartLocked(hk.scope)
		if part == nil {
			continue
		}
		i := slices.IndexFunc(part.eps, func(ep Endpoint) bool {
			ek, err := keyOf(ep.Spec())
			return err == nil && ek == hk.key
		})
		if i < 0 {
			continue
		}
		held = append(held, heldEndpoint{scope: hk.scope, key: hk.key, at: i, ep: part.eps[i], detach: a.detach[hk.key]})
		a.deleteLocked(part, i)
	}
	a.mu.Unlock()
	if len(held) == 0 {
		return nil
	}
	return func() bool {
		var unbind []func()
		put := false
		a.mu.Lock()
		for j := len(held) - 1; j >= 0; j-- {
			h := held[j]
			if a.closed {
				continue
			}
			part := a.findPartLocked(h.scope)
			if p, _ := a.findLocked(h.key); p != nil || part == nil {
				unbind = append(unbind, h.detach)
				if p == nil && a.detach[h.key] != nil {
					a.detachSetLocked(h.key, nil)
				}
				continue
			}
			a.insertLocked(part, min(h.at, len(part.eps)), h.ep)
			put = true
		}
		a.mu.Unlock()
		for _, d := range unbind {
			if d != nil {
				d()
			}
		}
		return put
	}
}
