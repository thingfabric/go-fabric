// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"context"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

type valuesKey struct{}

// TestManagerLifetimeCarriesValues: the manager's lifetime and its saves
// carry Config.Values' values, never its end (issue 814).
func TestManagerLifetimeCarriesValues(t *testing.T) {
	t.Parallel()
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), valuesKey{}, "daemon"))
	cancel()
	m, err := New(Config{Values: parent, Registry: &client.Registry{}, Images: softwareupdate.NewImages(softwareupdate.ImagesConfig{}), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer m.stopLife()
	for name, ctx := range map[string]context.Context{"life": m.life, "saves": m.saveCtx} {
		if v, _ := ctx.Value(valuesKey{}).(string); v != "daemon" || ctx.Err() != nil {
			t.Fatalf("%s: value %q, err %v; want %q, live", name, v, ctx.Err(), "daemon")
		}
	}
}
