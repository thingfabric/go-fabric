// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/store"
)

// stateForm is the kept state of a [contract.StateKeeper] in the server's own form,
// empty for none.
type stateForm struct{}

func (stateForm) holds(k *nvKey, srv contract.ClusterServer) bool { return k.srv == srv }

func (stateForm) read(srv contract.ClusterServer) (any, bool) {
	s, ok := srv.(contract.StateKeeper)
	if !ok {
		return nil, false
	}
	return s.MatterKeptState(), true
}

func (stateForm) encode(value any) (string, error) {
	s, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("node: a state kept as %T", value)
	}
	return s, nil
}

func (stateForm) storesHeld() bool { return false }

// stateKey is the state of srv's kept state on ep, nil for a server without one: of a
// bridged endpoint with a stable key, as [nonVolatile.timedKey].
func (v *nonVolatile) stateKey(ep *endpoint.Endpoint, slot nvSlot, srv contract.ClusterServer) *nvKey {
	if _, ok := srv.(contract.StateKeeper); !ok || ep.IsRoot() || ep.IsAggregator() || !comparableServer(srv) {
		return nil
	}
	if _, keyed := keyString(ep.SourceKey); !keyed {
		return nil
	}
	return v.keyState(nvID{slot: slot, state: true})
}

// keepState gives srv the state stored under k and stores each change of it from now
// on, until the returned function is called. A server whose place another one serves
// gets that one's state from the bridge at the swap, and not the stored one: what
// runs there is no state a start finds.
func (v *nonVolatile) keepState(ctx context.Context, k *nvKey, srv contract.ClusterServer, served bool) (unsubscribe func()) {
	keeper, ok := srv.(contract.StateKeeper)
	if k == nil || !ok {
		return func() {}
	}
	raw, _, err := v.takeStored(ctx, k, srv, false)
	unsubscribe = keeper.OnMatterKeptState(func(ctx context.Context) { v.heldChanged(ctx, k) })
	if err == nil && raw != "" && !served {
		err = keeper.MatterRestoreState(ctx, raw)
	}
	if err != nil {
		v.n.logger.WarnContext(ctx, "nonvolatile.restore", slog.String("key", k.setting), slog.Any("err", err))
	}
	return unsubscribe
}

// servesState reports that the bridge serves a [contract.StateKeeper] in slot now.
func (v *nonVolatile) servesState(slot nvSlot) bool {
	topo := v.n.br.Topology()
	if topo == nil {
		return false
	}
	for _, ep := range topo.Endpoints {
		if ep == nil || nvSlotOf(ep, slot.cluster) != slot {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			if _, ok := srv.(contract.StateKeeper); ok && srv.MatterDescribe().ID == slot.cluster {
				return true
			}
		}
	}
	return false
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
