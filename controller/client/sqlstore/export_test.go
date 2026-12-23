// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore

import (
	"context"
	"database/sql"

	"thingfabric.dev/go-fabric/store"
)

// SealWithoutScrub runs NewSealed's sealing transaction and stops before
// the scrub: a process that ends after the sealing committed.
func SealWithoutScrub(ctx context.Context, db *sql.DB, s store.Sealer) (int, error) {
	_, n, err := (&Store{db: db, sealer: s}).sealUnmarked(ctx)
	return n, err
}

// MetadataSealCanary is the reserved matter_client_metadata key of the
// registry's seal mark.
const MetadataSealCanary = metadataKeySealCanary

// V3ValueAAD is the aad a release before v4 sealed a value of
// matter_client_values under — the place of a node's secret entry then.
var V3ValueAAD = sealAAD
