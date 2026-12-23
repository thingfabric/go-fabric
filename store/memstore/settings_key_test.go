// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package memstore_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestSettingsRefuseANilKey: every Settings method refuses a nil key with
// an error and writes nothing; one name given as both kinds is
// store.ErrSettingKind; a SecretSetting reads back as it was written, as a
// memory store seals nothing.
func TestSettingsRefuseANilKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := memstore.New()
	if _, _, err := s.GetSetting(ctx, nil); err == nil {
		t.Error("GetSetting with a nil key")
	}
	if err := s.SetSetting(ctx, nil, "v"); err == nil {
		t.Error("SetSetting with a nil key")
	}
	if err := s.SetSettings(ctx, map[store.SettingKey]string{nil: "v"}); err == nil {
		t.Error("SetSettings with a nil key")
	}
	if _, _, err := s.CreateSetting(ctx, nil, "v"); err == nil {
		t.Error("CreateSetting with a nil key")
	}
	if err := s.DeleteSettings(ctx, store.Setting("a"), nil); err == nil {
		t.Error("DeleteSettings with a nil key")
	}
	err := s.SetSettings(ctx, map[store.SettingKey]string{store.Setting("k"): "a", store.SecretSetting("k"): "b"})
	if !errors.Is(err, store.ErrSettingKind) {
		t.Errorf("SetSettings with one name as both kinds = %v, want store.ErrSettingKind", err)
	}
	if _, ok, _ := s.GetSetting(ctx, store.Setting("k")); ok {
		t.Error("a refused SetSettings wrote a key")
	}
	secret := store.SecretSetting("host.secret")
	if err := s.SetSetting(ctx, secret, "s"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := s.GetSetting(ctx, secret); err != nil || !ok || v != "s" {
		t.Errorf("the secret reads %q, %v, %v", v, ok, err)
	}
}
