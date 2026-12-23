// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/store"
)

// bridgedUserLabelKeyRoot prefixes the settings key a bridged endpoint's
// UserLabel list is kept under, after its stable key — as the bridged
// NodeLabel's (endpointLabelKeyRoot). The root's and the Aggregator's lists
// keep their own keys (rootUserLabelsKey, aggregatorUserLabelsKey).
const bridgedUserLabelKeyRoot = "bridged_user_label."

// userLabelSync tracks the UserLabel servers of bridged endpoints whose
// list the store keeps (persistUserLabels).
type userLabelSync struct {
	// mu guards persisted: each server's key and change unsubscribe.
	mu        sync.Mutex
	persisted map[contract.ClusterServer]labelSub
}

// labelSub is a UserLabel server whose list the store keeps: its endpoint's
// stable key and the function that stops the saving.
type labelSub struct {
	at          string
	unsubscribe func()
}

// tracks reports whether the store keeps srv's list.
func (u *userLabelSync) tracks(srv contract.ClusterServer) bool {
	if !comparableServer(srv) {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	_, ok := u.persisted[srv]
	return ok
}

// release stops keeping the lists of the servers at endpointKeys (a
// forgotten endpoint's, [nonVolatile.forget]): their later changes are
// not stored, and a server met under such a key again is restored as a
// new one.
func (u *userLabelSync) release(endpointKeys []string) {
	u.mu.Lock()
	var unsubscribes []func()
	for srv, sub := range u.persisted {
		if slices.Contains(endpointKeys, sub.at) {
			unsubscribes = append(unsubscribes, sub.unsubscribe)
			delete(u.persisted, srv)
		}
	}
	u.mu.Unlock()
	for _, unsubscribe := range unsubscribes {
		unsubscribe()
	}
}

// persistUserLabels restores each UserLabel server of a bridged endpoint
// the node has not met before from the store and saves its later changes,
// under the endpoint's stable key — before the bridge serves the
// topology. LabelList is nonvolatile (quality N, matter.js
// packages/model/src/standard/elements/user-label.element.ts:21-22 at effbe2151),
// as the root's list is (buildLabels). A server met again in a reassembly
// keeps its subscription; one that left the topology is released. An
// endpoint without a stable key, and a server that is a value that cannot
// be compared,
// keep the list in memory only. A store
// that fails a restore read fails the topology (review II,
// R2-P6-store-2403): the servers restored before it are kept with the
// ones the node met already, and none is released.
func (n *Node) persistUserLabels(ctx context.Context, t *endpoint.Topology) error {
	n.userLabels.mu.Lock()
	defer n.userLabels.mu.Unlock()
	current := map[contract.ClusterServer]labelSub{}
	for _, ep := range t.Endpoints {
		if ep == nil {
			continue
		}
		at, ok := keyString(ep.SourceKey)
		if !ok {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			// A server that is a value that cannot be compared keeps its list in memory
			// only (comparableServer).
			if srv.MatterDescribe().ID != userlabeldef.ClusterID || !comparableServer(srv) {
				continue
			}
			if sub, met := n.userLabels.persisted[srv]; met {
				current[srv] = sub
				continue
			}
			unsubscribe, err := n.userLabel(context.WithoutCancel(ctx), bridgedLabelID(at), srv)
			if err != nil {
				if n.userLabels.persisted == nil {
					n.userLabels.persisted = map[contract.ClusterServer]labelSub{}
				}
				maps.Copy(n.userLabels.persisted, current)
				return err
			}
			current[srv] = labelSub{at: at, unsubscribe: unsubscribe}
		}
	}
	for srv, sub := range n.userLabels.persisted {
		if _, kept := current[srv]; !kept {
			sub.unsubscribe()
		}
	}
	n.userLabels.persisted = current
	return nil
}

// userLabel restores srv's LabelList, which id names, and saves each later
// change of it, through the nonvolatile persister's lock of the key
// ([nonVolatile.labelChanged]); it returns the function that stops the
// saving. A store that fails the read returns its error and subscribes
// nothing; a value that does not decode is logged and restores nothing.
func (n *Node) userLabel(ctx context.Context, id nvID, srv contract.ClusterServer) (unsubscribe func(), err error) {
	p, key := n.persisted, id.setting()
	v, ok, err := p.st.GetSetting(ctx, store.Setting(key))
	if err != nil {
		return nil, fmt.Errorf("node: load %s: %w", key, err)
	}
	if ok {
		var labels []userlabeldef.LabelStruct
		if uerr := json.Unmarshal([]byte(v), &labels); uerr != nil {
			p.logger.WarnContext(ctx, "label.restore", slog.String("key", key), slog.Any("err", uerr))
		} else if setter, isSetter := srv.(specserver.AttributeSetter); isSetter {
			labels = shortenStoredLabels(p.logger, key, labels)
			if err := setter.SetAttributes(ctx, specbase.Values{userlabeldef.AttrLabelList: spec.List[userlabeldef.LabelStruct](labels)}); err != nil {
				p.logger.WarnContext(ctx, "label.restore", slog.String("key", key), slog.Any("err", err))
			}
		}
	}
	return specserver.Changes(srv, func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, userlabeldef.AttrLabelList) {
			n.nonVolatile.labelChanged(ctx, id, srv)
		}
	}), nil
}
