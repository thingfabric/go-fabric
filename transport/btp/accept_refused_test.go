// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package btp

import "testing"

// TestAcceptNamesTheRefusalOfAHandshake: the end of a connection whose
// handshake request was refused is reported once, with what was wrong with
// the request, however the close and the platform's disconnect event
// interleave.
func TestAcceptNamesTheRefusalOfAHandshake(t *testing.T) {
	for name, tc := range map[string]struct {
		request string
		want    CloseReason
	}{
		"no version in common": {"656c05000000b90006", CloseIncompatibleVersions},
		"no version at all":    {"656c00000000b90006", CloseProtocolError},
		"a window of 0":        {"656c04000000b90000", CloseProtocolError},
	} {
		for range 50 {
			f, o, rec := newFakeGATT(), &opened{}, &btpEvents{}
			if err := Accept(f, o.open, Options{TimeSource: newFakeClock(), Observer: rec}); err != nil {
				t.Fatal(err)
			}
			f.write(unhex(t, tc.request))
			f.subscribe(MaximumATTMTU)
			if got := rec.closed(); len(got) != 1 || got[0] != tc.want || o.count() != 0 {
				t.Fatalf("%s: closed events %v, %d sessions; want one %q and none", name, got, o.count(), tc.want)
			}
		}
	}
}
