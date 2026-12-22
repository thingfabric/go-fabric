// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import "context"

// committed is the context a committed change's listeners get: ctx
// without its cancellation (concept v15, invariant I). A nil ctx is the
// background one, as [cluster.AttributeChanges] treats it, so a caller
// that passes none — a test's MatterWrite(nil, …) — reaches the
// listeners instead of panicking in [context.WithoutCancel].
//
//nolint:contextcheck // a nil ctx is the background one; any other is inherited, its cancellation stripped
func committed(ctx context.Context) context.Context {
	if ctx == nil {
		return context.WithoutCancel(context.Background())
	}
	return context.WithoutCancel(ctx)
}
