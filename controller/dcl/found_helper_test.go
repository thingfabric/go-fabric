// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import "errors"

// found is a lookup's (value, found) for a test that expects the lookup to
// complete: [ErrCertificateNotFound] is false, any other error fails
// loudly.
func found[T any](v T, err error) (T, bool) {
	if err != nil && !errors.Is(err, ErrCertificateNotFound) {
		panic(err)
	}
	return v, err == nil
}
