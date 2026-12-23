// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/dcl"
)

// TestManagerLocalImagesOwnGate (#708): AllowLocalImages offers the stored
// local images on its own, AllowTestImages the stored test-net images on
// its own; the check reports and the QueryImage answer offers the same
// set (BD-Matter-OTAManager-LocalImagesOwnGate).
func TestManagerLocalImagesOwnGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		test, local bool
		want        []offered
		file        string
	}{
		{"local on, test off: the local image, not the test one", false, true, []offered{{2, dcl.SourceLocal}}, storedFile(2, softwareupdate.ModeLocal)},
		{"test on, local off: the test image, not the local one", true, false, []offered{{3, dcl.SourceTest}}, storedFile(3, softwareupdate.ModeTest)},
		{"both off: neither", false, false, nil, ""},
		{"both on: the newest of both", true, true, []offered{{3, dcl.SourceTest}}, storedFile(3, softwareupdate.ModeTest)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, query := selectionRigWith(t, func(c *Config) {
				c.AllowTestImages, c.AllowLocalImages, c.DelegateConsentToRequestor = tc.test, tc.local, true
			})
			r.storeImage(t, 2, softwareupdate.ModeLocal)
			r.storeImage(t, 3, softwareupdate.ModeTest)
			if got := query(); !slices.Equal(got, tc.want) {
				t.Fatalf("the check reported %+v, want %+v", got, tc.want)
			}
			d, ok := r.offerToRequestor(true)
			if tc.file == "" {
				if ok {
					t.Fatalf("QueryImage offered %+v, want nothing", d)
				}
				return
			}
			if !ok || d.Filename != tc.file {
				t.Fatalf("QueryImage offered %+v %v, want %s", d, ok, tc.file)
			}
		})
	}
}
