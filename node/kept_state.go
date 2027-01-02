// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/store"
)

// keptForm is the [contract.KeptState] of a kind, in the server's own form, empty for
// none.
type keptForm struct{ kind contract.KeptStateKind }

func (keptForm) holds(k *nvKey, srv contract.ClusterServer) bool { return k.srv == srv }

func (f keptForm) read(srv contract.ClusterServer) (any, bool) {
	s := keptStateOf(srv, f.kind)
	if s == nil {
		return nil, false
	}
	return s.Value(), true
}

func (keptForm) encode(value any) (string, error) {
	s, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("node: a state kept as %T", value)
	}
	return s, nil
}

func (keptForm) storesHeld() bool { return false }

// keptStateOf is srv's state of the kind, nil for none.
func keptStateOf(srv contract.ClusterServer, kind contract.KeptStateKind) contract.KeptState {
	if k, ok := srv.(contract.KeptStateKeeper); ok {
		for _, s := range k.MatterKeptStates() {
			if s.Kind() == kind {
				return s
			}
		}
	}
	return nil
}

// keptStates are the states of srv on ep the persister keeps, the host's own server's
// among them: of a bridged endpoint, where the servers with such states are, and one
// with a stable key. Without it the number may be another device's in the next run.
func keptStates(ep *endpoint.Endpoint, srv contract.ClusterServer) []contract.KeptState {
	k, ok := srv.(contract.KeptStateKeeper)
	if !ok || ep.IsRoot() || ep.IsAggregator() || !comparableServer(srv) {
		return nil
	}
	if _, keyed := keyString(ep.SourceKey); !keyed {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(k.MatterKeptStates()), func(s contract.KeptState) bool {
		return !slices.Contains(contract.KeptStateKinds(), s.Kind())
	})
}

// logUnknownKinds names the states of srv that are not stored for their kind, which no
// erasure would find ([contract.KeptStateKinds]).
func (v *nonVolatile) logUnknownKinds(ctx context.Context, slot nvSlot, srv contract.ClusterServer) {
	k, ok := srv.(contract.KeptStateKeeper)
	if !ok {
		return
	}
	for _, s := range k.MatterKeptStates() {
		if !slices.Contains(contract.KeptStateKinds(), s.Kind()) {
			v.n.logger.DebugContext(ctx, "nonvolatile.kept_kind_unknown", slog.String("kind", string(s.Kind())),
				slog.String("endpoint", slot.at), slog.Uint64("cluster", uint64(slot.cluster)))
		}
	}
}

// keepState gives srv the value stored of its state and stores each change of it from
// now on, until the returned function is called. A server whose place the bridge has a
// state for, of a server it serves or of a device that was taken out, gets that one at
// the swap, and not the stored one: it is no state a start finds.
func (v *nonVolatile) keepState(ctx context.Context, slot nvSlot, srv contract.ClusterServer, state contract.KeptState) (unsubscribe func()) {
	k := v.keyState(nvID{slot: slot, kept: state.Kind()})
	raw, _, err := v.takeStored(ctx, k, srv, false)
	unsubscribe = state.OnChange(func(context.Context) { v.keptChanged(ctx, k) })
	if err == nil && raw != "" && !v.n.br.HoldsKeptState(slot.at, slot.cluster, state.Kind()) {
		err = state.Restore(ctx, raw)
	}
	if err != nil {
		v.n.logger.WarnContext(ctx, "nonvolatile.restore", slog.String("key", k.setting), slog.Any("err", err))
	}
	return unsubscribe
}

// keptChanged stores the state k's server keeps now.
func (v *nonVolatile) keptChanged(ctx context.Context, k *nvKey) {
	k.store.Lock()
	defer k.store.Unlock()
	k.changed = true
	v.settle(ctx, k)
}

// settleKept stores what the servers in place after a reassembly keep: a state that a
// server dropped while the one to replace it was met already is still stored.
func (v *nonVolatile) settleKept(ctx context.Context) {
	v.mu.Lock()
	var keys []*nvKey
	for id, k := range v.keys {
		if id.kept != "" && !v.stopped {
			keys = append(keys, k)
		}
	}
	v.mu.Unlock()
	for _, k := range keys {
		v.keptChanged(ctx, k)
	}
}

// dropKeptOf has srv keep nothing. A host that panics at the end of one state leaves the
// others dropped.
func (v *nonVolatile) dropKeptOf(ctx context.Context, srv contract.ClusterServer) {
	if k, ok := srv.(contract.KeptStateKeeper); ok {
		for _, s := range k.MatterKeptStates() {
			v.n.contain("kept_state", func() { s.Drop(ctx) })
		}
	}
}

// dropKept has every server met let go of what it keeps, or end it, after a factory
// reset stopped the node: a device the host adds to the next one would bring it along,
// and the erased store says nothing of an appliance that is still paused.
func (v *nonVolatile) dropKept(ctx context.Context) {
	v.mu.Lock()
	servers := slices.Collect(maps.Keys(v.servers))
	v.mu.Unlock()
	v.n.br.DropAllKeptStates(ctx)
	for _, srv := range servers {
		v.dropKeptOf(ctx, srv)
	}
}

// takeStored takes k over for srv and returns the value last held for it: the store's,
// or, while the store owes a change, the one of the server before. restoring counts it
// as unsettled until [nonVolatile.restored].
func (v *nonVolatile) takeStored(ctx context.Context, k *nvKey, srv contract.ClusterServer, restoring bool) (raw string, found bool, err error) {
	raw, found, err = v.n.persisted.st.GetSetting(ctx, store.Setting(k.setting))
	k.store.Lock()
	defer k.store.Unlock()
	if restoring {
		k.unsettled++
	}
	if k.owed {
		if held, ok := v.heldForm(k); ok {
			k.srv = srv
			return held, true, nil
		}
	}
	k.srv = srv
	if err == nil {
		k.stored, k.known = raw, true
	}
	return raw, found, err
}
