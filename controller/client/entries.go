// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/store"
)

// The node's own entries — its settings, its commissioning record, its
// ICD registration and its onboarding code — are kept beside the image in
// a key space of their own: [Store.SaveEntries] and [Store.LoadEntry] name
// an entry by its key, the image is addressed by endpoint, cluster and
// attribute through [Store.Save], and the two never meet. A report of the
// peer reaches the store through the image's Save only (the persister,
// cache.go), so no attribute a device reports can land on an entry
// (issue 36). A secret travels with its key: the ICD Check-In keys and the
// onboarding code, which holds the device's setup passcode, are entries of
// their own whose keys are [store.SecretSetting]s, so a sealing store seals
// them without a list of its own (issue 165).
const (
	entrySettings       store.Setting       = "settings"
	entryRecord         store.Setting       = "record"
	entryICD            store.Setting       = "icd"
	entryICDKeys        store.SecretSetting = "icd.keys"
	entryOnboarding     store.Setting       = "onboarding"
	entryOnboardingCode store.SecretSetting = "onboarding.code"
)

// entryFields are one entry's stored fields, each a TLV element under the
// field's number; a nil value deletes the field.
type entryFields = map[uint32][]byte

// splitEntry puts values' fields named in secret under secretKey and the
// others under key, for one [Store.SaveEntries].
func splitEntry(values entryFields, key store.Setting, secretKey store.SecretSetting, secret ...uint32) map[store.SettingKey]entryFields {
	plain, sealed := entryFields{}, entryFields{}
	for id, b := range values {
		if slices.Contains(secret, id) {
			sealed[id] = b
		} else {
			plain[id] = b
		}
	}
	return map[store.SettingKey]entryFields{key: plain, secretKey: sealed}
}

// loadEntries reads the node's entries under keys and merges their fields.
func loadEntries(ctx context.Context, st Store, nodeID string, keys ...store.SettingKey) (entryFields, error) {
	out := entryFields{}
	for _, k := range keys {
		fields, err := st.LoadEntry(ctx, nodeID, k)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, fields)
	}
	return out, nil
}
