// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"fmt"
	"testing"
)

// goldenStructKey is a composite [SourceKey] of the shape an owner with
// several coordinates renders.
type goldenStructKey struct {
	Central, Device string
	Channel         int
}

func (k goldenStructKey) String() string {
	return fmt.Sprintf("%s|%s|%d", k.Central, k.Device, k.Channel)
}

// TestUniqueIDGolden pins the UniqueID a bridged endpoint publishes for a
// key under a fixed salt: the rendering of a [SourceKey] is the persisted
// endpoint identity, so a change of renderSourceKey or of the derivation
// re-fingerprints every paired endpoint. The values were taken from the
// derivation before renderSourceKey took a [SourceKey] (review E17 #49);
// the salt is held fixed because its source moves separately (D7).
func TestUniqueIDGolden(t *testing.T) {
	t.Parallel()
	salt := [16]byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10}
	sk := StringKey("ccu1|ABC001|2|custom|STATE")
	for _, c := range []struct {
		name string
		key  SourceKey
		zero string
		set  string
	}{
		{"StringKey", StringKey("ccu1|ABC001|2|custom|STATE"), "2e55ce3fa63d52dcd8a8e765fd00644b", "e0224693d921d4cf82d541dde149d023"},
		{"pointer", &sk, "2e55ce3fa63d52dcd8a8e765fd00644b", "e0224693d921d4cf82d541dde149d023"},
		{"struct", goldenStructKey{"ccu", "DEV", 3}, "3a2dca506cb1e5eae625c844ce9eb1e8", "8b50d396b0347937063bd2bbc89c7844"},
		{"utf-8", StringKey("ünïcode|ß"), "37c86563d4a9997789b3ee6713827b1f", "ed66e2eef30f154890c5ec4ba8707fdf"},
	} {
		if got := uniqueIDSalted([16]byte{}, c.key); got != c.zero {
			t.Errorf("%s, zero salt: UniqueID %s, want %s", c.name, got, c.zero)
		}
		if got := uniqueIDSalted(salt, c.key); got != c.set {
			t.Errorf("%s, fixed salt: UniqueID %s, want %s", c.name, got, c.set)
		}
	}
}
