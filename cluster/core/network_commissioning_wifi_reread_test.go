// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// busySettings is a store whose first reads of the Wi-Fi networks fail.
type busySettings struct {
	*memstore.Store
	busy atomic.Int32
}

func (b *busySettings) GetSetting(ctx context.Context, key store.SettingKey) (value string, ok bool, err error) {
	if key.Name() == wifiNetworksKey.Name() && b.busy.Add(-1) >= 0 {
		return "", false, errors.New("disk I/O error")
	}
	return b.Store.GetSetting(ctx, key)
}

// TestStoredNetworksAreReadAgain: a store that could not be read at the start is read
// again while the server runs; the network is joined, and a commissioning can store
// its list.
func TestStoredNetworksAreReadAgain(t *testing.T) {
	t.Parallel()
	st := &busySettings{Store: memstore.New()}
	if err := st.SetSetting(t.Context(), wifiNetworksKey, `[{"ssid":"aG9tZQ==","credentials":"c2VjcmV0MTI="}]`); err != nil {
		t.Fatal(err)
	}
	st.busy.Store(4)
	clk, d := clocktest.New(time.Unix(1_700_000_000, 0)), newLinkDriver("home")
	w, err := NewWiFiNetworkCommissioning(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: d, Store: st, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	w.Start(t.Context(), t.Context())
	if got := wifiNetworks(t, w); len(got) != 0 {
		t.Fatalf("networks %v before the store could be read", got)
	}
	for i := 0; i < 60 && d.joinCount() == 0; i++ {
		clk.Advance(time.Second)
		clk.Yield()
	}
	if got := awaitJoin(t, d); got != "home" {
		t.Errorf("joined %q", got)
	}
	if got := wifiNetworks(t, w); len(got) != 1 || string(got[0].NetworkId) != "home" {
		t.Errorf("networks %v, want the stored one", got)
	}
	if _, err := w.PrepareCommit(t.Context()); err != nil {
		t.Errorf("PrepareCommit = %v", err)
	}
}
