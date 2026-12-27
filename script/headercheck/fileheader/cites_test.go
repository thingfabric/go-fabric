// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"slices"
	"testing"
)

// TestCites: a test that names a project, or a file of one, has its notice; a
// file that is no test needs a portion, and a check of the projects names them
// as what it reads.
func TestCites(t *testing.T) {
	t.Parallel()
	const (
		general = "connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0"
		ofA     = "connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0"
		server  = "matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0"
	)
	notices, err := ParseNotices("matter.js\t*\t2022-2026 Matter.js Authors\n" +
		"connectedhomeip\t*\t2020-2026 Project CHIP Authors\nconnectedhomeip\tsrc/app/A." + "cpp\t2023 Project CHIP Authors\n" +
		"matterjs-server\t*\t2025-2026 Open Home Foundation\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, file, text, want string }{
		{"no source", "a/x_test.go", "Own words about a microchip.", Copyright},
		{"matter.js", "a/x_test.go", "The value matter.js answers.", derivedFrom(usualClaim)},
		{"a file of it", "a/x_test.go", "As InteractionServer." + "ts:12 has it.", derivedFrom(usualClaim)},
		{"matterjs-server by a path", "a/x_test.go", "See packages/ws-controller/src/x." + "ts:3.", derivedFrom(server)},
		{"matterjs-server by its other package", "a/x_test.go", "See packages/custom-clusters/src/x." + "ts:3.", derivedFrom(server)},
		{"matterjs-server by a test", "a/x_test.go", "Cases of ServerThing.test.ts.", derivedFrom(server)},
		{"connectedhomeip", "a/x_test.go", "As connectedhomeip answers.", derivedFrom(general)},
		{"chip", "a/x_test.go", "What chip's server does.", derivedFrom(general)},
		{"its tool alone", "a/x_test.go", "What chip-tool sends.", Copyright},
		{"a file of it", "a/x_test.go", "chip's A." + "cpp:12.", derivedFrom(ofA)},
		{"a file of another project", "a/x_test.go", "As mdns_component." + "cpp:140 has it.", Copyright},
		{"both", "a/x_test.go", "matter.js and src/app/A." + "cpp agree.", derivedFrom(usualClaim + "; from " + ofA)},
		{"a helper", "a/testdata/x/x.go", "As matter.js.", derivedFrom(usualClaim)},
		{"no test", "a/x.go", "As matter.js, X." + "ts:12.", Copyright},
		{"a check of the projects", "script/citecheck/x_test.go", "A citation of matter.js.", Copyright},
	} {
		tree := newTree("", map[string]bool{"ServerThing.test.ts": true}, &List{})
		tree.notices = notices
		tree.add(tc.file, []byte(head+"package a\n\n// "+tc.text+"\nvar _ = 0\n"))
		if got, err := tree.Want(tc.file); got != tc.want || err != nil {
			t.Errorf("%s: %q, %v, want %q", tc.name, got, err, tc.want)
		}
	}
	tree := newTree("", nil, &List{})
	tree.add("a/x_test.go", []byte(head+"package a\n\n// A."+"cpp:1, B."+"cpp:2 and src/two/B."+"cpp:3, gone."+"cpp:4.\n"))
	tree.add("a/x.go", []byte(head+"package a\n\n// C."+"cpp:1.\n"))
	if got, want := tree.CitedCHIP([]string{"src/app/A." + "cpp", "src/one/B." + "cpp", "src/two/B." + "cpp", "src/C." + "cpp"}), []string{"src/app/A." + "cpp", "src/two/B." + "cpp"}; !slices.Equal(got, want) {
		t.Errorf("CitedCHIP: %q, want %q", got, want)
	}
}
