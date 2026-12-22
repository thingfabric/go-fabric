// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"database/sql"
	"fmt"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// storeFields is a node.Store variant's fields, for a test that changes one
// of them on a fixture's store.
type storeFields struct {
	Path        string
	DB          *sql.DB
	Sealer      node.Sealer
	Credentials store.Port
	Endpoints   endpoint.Store
}

// storeOf returns s's fields.
func storeOf(s node.Store) storeFields {
	switch v := s.(type) {
	case node.StorePath:
		return storeFields{Path: v.Path, Sealer: v.Sealer, Credentials: v.Credentials, Endpoints: v.Endpoints}
	case node.StoreDB:
		return storeFields{DB: v.DB, Sealer: v.Sealer, Credentials: v.Credentials, Endpoints: v.Endpoints}
	case node.StorePorts:
		return storeFields{Credentials: v.Credentials, Endpoints: v.Endpoints}
	}
	panic(fmt.Sprintf("store variant %T", s))
}

// withStore returns s with change applied, as the variant s is.
func withStore(s node.Store, change func(*storeFields)) node.Store {
	f := storeOf(s)
	change(&f)
	switch s.(type) {
	case node.StorePath:
		return node.StorePath{Path: f.Path, Sealer: f.Sealer, Credentials: f.Credentials, Endpoints: f.Endpoints}
	case node.StoreDB:
		return node.StoreDB{DB: f.DB, Sealer: f.Sealer, Credentials: f.Credentials, Endpoints: f.Endpoints}
	}
	return node.StorePorts{Credentials: f.Credentials, Endpoints: f.Endpoints}
}
