// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package keysetrule_test

import (
	"bytes"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/internal/keysetrule"
	"thingfabric.dev/go-fabric/store"
)

func TestJudge(t *testing.T) {
	t.Parallel()
	k := bytes.Repeat([]byte{7}, keysetrule.KeySize)
	const off = keysetrule.StartDisabled
	set := func(k0 []byte, s0 uint64, k1 []byte, s1 uint64, k2 []byte, s2 uint64) store.GroupKeySet {
		return store.GroupKeySet{
			GroupKeySetID: 1, EpochKey0: k0, EpochStart0: s0, EpochKey1: k1, EpochStart1: s1, EpochKey2: k2, EpochStart2: s2,
		}
	}
	for name, tc := range map[string]struct {
		in     store.GroupKeySet
		err    error
		epochs int
	}{
		"one epoch":                            {in: set(k, 1, nil, 0, nil, 0), epochs: 1},
		"two epochs":                           {in: set(k, 1, k, 2, nil, 0), epochs: 2},
		"three epochs":                         {in: set(k, 1, k, 2, k, 3), epochs: 3},
		"an empty key is none":                 {in: set(k, 1, []byte{}, 0, nil, 0), epochs: 1},
		"the last epoch disabled":              {in: set(k, 1, k, 2, k, off), epochs: 2},
		"a disabled epoch without a key":       {in: set(k, 1, nil, off, nil, 0), epochs: 1},
		"start time 0":                         {in: set(k, 0, nil, 0, nil, 0), err: keysetrule.ErrEpochs},
		"no first key":                         {in: set(nil, 1, nil, 0, nil, 0), err: keysetrule.ErrEpochs},
		"the first epoch disabled":             {in: set(k, off, nil, 0, nil, 0), err: keysetrule.ErrEpochs},
		"the second not after the first":       {in: set(k, 2, k, 2, nil, 0), err: keysetrule.ErrEpochs},
		"the third not after the second":       {in: set(k, 1, k, 3, k, 2), err: keysetrule.ErrEpochs},
		"the third without the second":         {in: set(k, 1, nil, 0, k, 3), err: keysetrule.ErrEpochs},
		"the third with the second disabled":   {in: set(k, 1, k, off, k, 3), err: keysetrule.ErrEpochs},
		"a start time without a key":           {in: set(k, 1, nil, 2, nil, 0), err: keysetrule.ErrEpochs},
		"a short key":                          {in: set(k[:15], 1, nil, 0, nil, 0), err: keysetrule.ErrKeySize},
		"a long key, before the start times":   {in: set(k, 0, append(k[:16:16], 1), 0, nil, 0), err: keysetrule.ErrKeySize},
		"a short key of an epoch not in use":   {in: set(k, 1, k[:3], off, nil, 0), err: keysetrule.ErrKeySize},
		"a second without a start time of its": {in: set(k, 1, k, 0, nil, 0), err: keysetrule.ErrEpochs},
	} {
		got, err := keysetrule.Judge(tc.in)
		if !errors.Is(err, tc.err) || (err == nil) != (tc.err == nil) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.err)
			continue
		}
		if err != nil {
			continue
		}
		n := 0
		for _, key := range [][]byte{got.EpochKey0, got.EpochKey1, got.EpochKey2} {
			if key != nil {
				n++
			}
		}
		if n != tc.epochs || got.GroupKeySetID != 1 {
			t.Errorf("%s: %d epochs of set %d, want %d of 1", name, n, got.GroupKeySetID, tc.epochs)
		}
		for i, e := range []struct {
			key   []byte
			start uint64
		}{{got.EpochKey1, got.EpochStart1}, {got.EpochKey2, got.EpochStart2}} {
			if e.key == nil && e.start != 0 {
				t.Errorf("%s: epoch %d is not in use and starts at %d", name, i+1, e.start)
			}
		}
	}
}
