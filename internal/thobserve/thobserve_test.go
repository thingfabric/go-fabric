// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thobserve

import (
	"context"
	"testing"
)

func TestFrom(t *testing.T) {
	t.Parallel()
	if From(context.Background()) != nil {
		t.Error("a context without a sink has one")
	}
	var got Invoke
	ctx := context.WithoutCancel(With(context.Background(), func(in Invoke) { got = in }))
	From(ctx)(Invoke{Command: 4})
	if got.Command != 4 {
		t.Errorf("the sink saw %+v", got)
	}
}
