// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"slices"
	"strings"
	"testing"
)

// TestSdpCodecsKeepTheOrderOfTheirPayloads: a section's codecs are listed
// in the order its payload types first appear; a payload type mapped twice
// keeps its place and takes the later codec, and a codec is listed once.
func TestSdpCodecsKeepTheOrderOfTheirPayloads(t *testing.T) {
	t.Parallel()
	offer := strings.Join([]string{
		"v=0", "m=video 9 UDP/TLS/RTP/SAVPF 99 96 97 98 100", "a=recvonly",
		"a=rtpmap:99 VP8/90000", "a=rtpmap:96 H265/90000", "a=rtpmap:97 AV1/90000",
		"a=rtpmap:98 H265/90000", "a=rtpmap:99 h264/90000", "a=rtpmap:100 VP9/90000", "",
	}, "\r\n")
	got := parseSdpVideoConstraints(offer).video.codecs
	if want := []string{"H264", "H265", "AV1", "VP9"}; !slices.Equal(got, want) {
		t.Fatalf("codecs %v, want %v", got, want)
	}
}
