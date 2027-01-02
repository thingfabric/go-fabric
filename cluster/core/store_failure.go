// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"errors"

	"thingfabric.dev/go-fabric/internal/observe"
)

// storeFailure shields a store's error that a security-path server reports
// under a status of its own — FAILURE on the AccessControl and
// GroupKeyManagement writes and commands and on the OperationalCredentials
// fabric reads: wrapped with %w, errors.Is still reaches the store's error
// and every error in its chain, errors.As reaches none of them. A host's
// contract.StatusError in the store's chain therefore does not choose the
// wire status — the dispatcher answers a host status it finds with errors.As
// before any other (specserver.StatusOf) — and the server's own status
// stands, as chip answers FAILURE for every error that is no IM status
// (src/protocols/interaction_model/StatusCode.cpp:41-63 at 043d5633).
func storeFailure(err error) error {
	if err == nil {
		return nil
	}
	if observe.Panicked(err) {
		return err // it names no status, and the dispatcher looks for the panic
	}
	return &shieldedStoreError{err: err}
}

// shieldedStoreError is [storeFailure]'s error: it answers errors.Is for its
// chain through Is and has no Unwrap, so errors.As stops at it.
type shieldedStoreError struct{ err error }

// Error is the store's error's message.
func (e *shieldedStoreError) Error() string { return e.err.Error() }

// Is reports whether target is in the store's error's chain.
func (e *shieldedStoreError) Is(target error) bool { return errors.Is(e.err, target) }
