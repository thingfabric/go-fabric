// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package fabrictest

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// The stored record of a client node: cluster recordCluster on endpoint 0,
// its commissionedAt field recCommissionedAt (controller/client/record.go:28
// and :39). They are unexported there; the test in this package that runs
// FailNodeLoad against a real restart holds them to the registry.
const (
	storedRecordCluster    datatype.ClusterID = 0xFFFF_FFFE
	storedCommissionedAtID uint32             = 5
)

// FailNodeLoad leaves the stored node nodeID in the database of cfg so that
// the next [controller.New] on cfg loads it unavailable: the registry keeps
// it with its stored address ([client.Registry.GetByAddress] finds it), not
// commissioned, its LoadError wrapping [client.ErrLoadFailed]. It is what
// a host test needs to drive the path for a node that failed to load —
// [client.Registry.Forget], a remove that drops it — with the facade and
// fabrictest only.
//
// It replaces one field of the node's stored record, its commissionedAt,
// with a value that is not a timestamp; the peer address field is not
// touched, so the address survives (controller/client/registry.go restore
// and storedPeerAddress). The node must be stored — paired by a controller
// on cfg — and that controller closed: FailNodeLoad writes below a running
// registry's cache, which would overwrite it on its next save. cfg is the
// configuration the controller ran on, built by [Site.ControllerConfig] or
// by the host; a cfg with a Sealer opens the store sealed, as
// controller.New does.
func FailNodeLoad(tb testing.TB, cfg controller.Config, nodeID string) {
	tb.Helper()
	if cfg.DB == nil {
		tb.Fatal("fabrictest: FailNodeLoad: the configuration has no DB")
	}
	st := sqlstore.New(cfg.DB)
	if cfg.Sealer != nil {
		var err error
		if st, err = sqlstore.NewSealed(context.Background(), cfg.DB, cfg.Sealer); err != nil {
			tb.Fatalf("fabrictest: FailNodeLoad: open the sealed store: %v", err)
		}
	}
	ids, err := st.NodeIDs(tb.Context())
	if err != nil {
		tb.Fatalf("fabrictest: FailNodeLoad: %v", err)
	}
	if !slices.Contains(ids, nodeID) {
		// A Save would create the node with this one field and no address —
		// a node GetByAddress cannot find, not the one the caller means.
		tb.Fatalf("fabrictest: FailNodeLoad: no stored node %q (stored: %q)", nodeID, ids)
	}
	e := tlv.NewEncoder()
	e.PutUTF8(tlv.AnonymousTag(), "not a timestamp")
	b, err := e.Bytes()
	if err != nil {
		tb.Fatalf("fabrictest: FailNodeLoad: %v", err)
	}
	if err := st.Save(tb.Context(), nodeID, 0, storedRecordCluster, map[datatype.AttributeID][]byte{datatype.AttributeID(storedCommissionedAtID): b}, nil); err != nil {
		tb.Fatalf("fabrictest: FailNodeLoad: %v", err)
	}
}
