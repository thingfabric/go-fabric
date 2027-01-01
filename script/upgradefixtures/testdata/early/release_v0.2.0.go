// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.2.0

package main

import (
	"context"
	"database/sql"

	"thingfabric.dev/go-fabric/store"
)

func writeRelease(_ context.Context, _ *sql.DB, _ *store.Store, exp *expectation) {
	exp.LeftOut = []string{"UniqueID of a bridged endpoint: the release stores none"}
}
