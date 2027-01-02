// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package softwareupdate

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/dcl"
)

// found is a lookup's (value, found) for a test that expects the lookup to
// complete: [dcl.ErrNotFound] is false, any other error fails loudly.
func found[T any](v T, err error) (T, bool) {
	if err != nil && !errors.Is(err, dcl.ErrNotFound) {
		panic(err)
	}
	return v, err == nil
}

// findAll lists the stored images opts selects from a store that must be read
// whole.
func findAll(t *testing.T, imgs *Images, opts FindOptions) []StoredImage {
	t.Helper()
	stored, err := imgs.Find(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}
