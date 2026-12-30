// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"strings"
	"testing"
	"unicode/utf8"

	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestInterfaceNameCutToTheConstraint: NetworkInterfaces serves an OS
// interface name cut to the field's "max 32" in bytes, never inside a
// rune.
func TestInterfaceNameCutToTheConstraint(t *testing.T) {
	t.Parallel()
	maxInterfaceName := maxLength(gendiagdef.NetworkInterfaceDef(versiontest.Profile()).Fields, "Name")
	if maxInterfaceName != 32 {
		t.Fatalf("NetworkInterface.Name maximum %d, want the snapshot's 32", maxInterfaceName)
	}
	for _, c := range []struct{ in, want string }{
		{"en0", "en0"},
		{strings.Repeat("a", 32), strings.Repeat("a", 32)},
		{strings.Repeat("b", 40), strings.Repeat("b", 32)},
		{strings.Repeat("c", 31) + "äx", strings.Repeat("c", 31)}, // "ä" would end at byte 33
		{strings.Repeat("d", 30) + "äx", strings.Repeat("d", 30) + "ä"},
	} {
		got := interfaceName(c.in, maxInterfaceName)
		if got != c.want || len(got) > 32 || !utf8.ValidString(got) {
			t.Errorf("interfaceName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
