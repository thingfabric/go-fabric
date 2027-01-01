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
		return !slices.Contains(contract.KeptStateKinds(), s.Kind()) // no erasure would find it
	})
}

// keepState gives srv the value stored of its state and stores each change of it from
// now on, until the returned function is called. A server whose place another one
// serves gets that one's state from the bridge at the swap, and not the stored one:
// what runs there is no state a start finds. Of old, a server that had the slot before
// and was taken out of the topology, it gets what that one still keeps.
func (v *nonVolatile) keepState(ctx context.Context, slot nvSlot, srv, old contract.ClusterServer, state contract.KeptState) (unsubscribe func()) {
	k := v.keyState(nvID{slot: slot, kept: state.Kind()})
	raw, _, err := v.takeStored(ctx, k, srv, false)
	unsubscribe = state.OnChange(func(context.Context) { v.keptChanged(ctx, k) })
	if !v.servesKept(slot, state.Kind()) {
		if former := keptStateOf(old, state.Kind()); former != nil {
			raw, err = former.Value(), nil
			former.Precede(ctx, state)
		}
		if err == nil && raw != "" {
			err = state.Restore(ctx, raw)
		}
	}
	if err != nil {
		v.n.logger.WarnContext(ctx, "nonvolatile.restore", slog.String("key", k.setting), slog.Any("err", err))
	}
	return unsubscribe
}

// servesKept reports that the bridge serves a state of the kind in slot now.
func (v *nonVolatile) servesKept(slot nvSlot, kind contract.KeptStateKind) bool {
	topo := v.n.br.Topology()
	if topo == nil {
		return false
	}
	for _, ep := range topo.Endpoints {
		if ep == nil || nvSlotOf(ep, slot.cluster) != slot {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			if srv.MatterDescribe().ID == slot.cluster && keptStateOf(srv, kind) != nil {
				return true
			}
		}
	}
	return false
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

// dropKeptOf has srv keep nothing.
func dropKeptOf(ctx context.Context, srv contract.ClusterServer) {
	if k, ok := srv.(contract.KeptStateKeeper); ok {
		for _, s := range k.MatterKeptStates() {
			s.Drop(ctx)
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
	for _, srv := range servers {
		dropKeptOf(ctx, srv)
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
