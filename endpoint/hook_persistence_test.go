// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import "context"

// hookPersistence is a [Persistence] over plain hooks for tests: neither
// can refuse, so a save never fails; a missing hook keeps its state for the
// life of the process.
type hookPersistence struct {
	onLabel func(SourceKey, string)
	scenes  interface {
		LoadScenes(key SourceKey) []byte
		SaveScenes(key SourceKey, table []byte)
	}
}

func (h hookPersistence) SaveNodeLabel(_ context.Context, key SourceKey, label string) error {
	if h.onLabel != nil {
		h.onLabel(key, label)
	}
	return nil
}

func (h hookPersistence) LoadScenes(_ context.Context, key SourceKey) ([]byte, error) {
	if h.scenes == nil {
		return nil, nil
	}
	return h.scenes.LoadScenes(key), nil
}

func (h hookPersistence) SaveScenes(_ context.Context, key SourceKey, table []byte) error {
	if h.scenes != nil {
		h.scenes.SaveScenes(key, table)
	}
	return nil
}
