// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"reflect"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// keptSlot names which of the endpoint's materialisation sources a kept
// server was built from.
type keptSlot uint8

const (
	keptMeasurement keptSlot = iota // Endpoint.Measurement
	keptPowerSource                 // Endpoint.PowerSource
)

// keptKey identifies a kept server on its endpoint.
type keptKey struct {
	slot    keptSlot
	cluster datatype.ClusterID
}

// keptServer is a kept instance and the source it was built from.
type keptServer struct {
	src any
	srv contract.ClusterServer
}

// keepStateful replaces every [contract.ClusterDescription] in built — what the
// materialiser of slot just built from src — by the instance the endpoint
// keeps for that slot and cluster when it was built from the same source,
// and keeps the new one otherwise. A kept server of the slot whose cluster
// the materialiser no longer builds is dropped. A kept server that is
// replaced or dropped is retired: the bridge takes it and closes it
// ([Endpoint.TakeRetiredServers]), so a server that follows its source
// stops following it.
//
// The endpoint of the newest assembly decides: an endpoint of an older
// one that shares the state — the superseded topology, still serving a
// read during a reassembly — is handed the kept instance when its source
// is the kept one's, and otherwise the instance it just built, unkept; it
// never replaces what the newer endpoint keeps. Safe for concurrent use:
// two dispatches that materialise at once hand out the same instance.
func (e *Endpoint) keepStateful(slot keptSlot, src any, built []contract.ClusterServer) []contract.ClusterServer {
	st := e.endpointState()
	st.instMu.Lock()
	defer st.instMu.Unlock()
	superseded := e.gen < st.keptGen
	if !superseded {
		st.keptGen = e.gen
	}
	seen := map[datatype.ClusterID]struct{}{}
	for i, s := range built {
		if s == nil || !s.MatterDescribe().KeepInstance {
			continue
		}
		key := keptKey{slot: slot, cluster: s.MatterDescribe().ID}
		seen[key.cluster] = struct{}{}
		k, ok := st.kept[key]
		if ok && sameSource(k.src, src) {
			built[i] = k.srv
			continue
		}
		if superseded {
			continue
		}
		if ok {
			st.retired = append(st.retired, k.srv)
		}
		if st.kept == nil {
			st.kept = map[keptKey]keptServer{}
		}
		st.kept[key] = keptServer{src: src, srv: s}
	}
	if superseded {
		return built
	}
	for key, k := range st.kept {
		if _, ok := seen[key.cluster]; key.slot == slot && !ok {
			st.retired = append(st.retired, k.srv)
			delete(st.kept, key)
		}
	}
	return built
}

// TakeRetiredServers returns, and forgets, the servers the endpoint kept
// and no longer hands out: a kept instance a new source under the same key
// replaced, or one whose cluster the materialiser no longer builds
// ([contract.ClusterDescription].KeepInstance). The bridge closes each
// ([contract.Lifecycle]) when it brings its servers in line with the
// topology it serves, as it closes a server a reassembly dropped.
func (e *Endpoint) TakeRetiredServers() []contract.ClusterServer {
	if e == nil {
		return nil
	}
	st := e.endpointState()
	st.instMu.Lock()
	defer st.instMu.Unlock()
	out := st.retired
	st.retired = nil
	return out
}

// sameSource reports whether a and b are the same materialisation source.
// It never panics: a source whose dynamic value is not comparable is never
// the same as another (R2-C2-api-0651 is the same trap).
func sameSource(a, b any) bool {
	if a == nil || b == nil {
		return false
	}
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	if va.Type() != vb.Type() || !va.Comparable() || !vb.Comparable() {
		return false
	}
	return va.Equal(vb)
}
