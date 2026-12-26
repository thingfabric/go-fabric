// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package der

// A port of describe("decodeDate") of matter.js
// packages/general/test/codec/DerCodecTest.ts:102-164 at 2fc8945be. What
// matter.js encodes with DerCodec.encode, encoding/asn1 encodes here, as the
// module's certificates are.

import (
	"encoding/asn1"
	"strings"
	"testing"
	"time"
)

func timeNode(tag byte, text string) *Node { return &Node{Tag: tag, Bytes: []byte(text)} }

func TestTimeParityMatterJS(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		tag  byte
		text string
		want time.Time
	}{
		{"decodes UTCTime 491231235959Z", TagUTCTime, "491231235959Z", time.Date(2049, 12, 31, 23, 59, 59, 0, time.UTC)},
		{"decodes UTCTime 500101000000Z", TagUTCTime, "500101000000Z", time.Date(1950, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"decodes GeneralizedTime", TagGeneralizedTime, "99991231235959Z", time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)},
		{"decodes a GeneralizedTime year below 100 as itself", TagGeneralizedTime, "00490101000000Z", time.Date(49, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := Time(timeNode(tc.tag, tc.text)); err != nil || !got.Equal(tc.want) {
				t.Fatalf("Time = %v, %v; want %v", got, err, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		at  time.Time
		tag byte
	}{
		{time.Date(1949, 12, 31, 23, 59, 59, 0, time.UTC), TagGeneralizedTime},
		{time.Date(1950, 1, 1, 0, 0, 0, 0, time.UTC), TagUTCTime},
		{time.Date(2049, 12, 31, 23, 30, 0, 0, time.UTC), TagUTCTime},
		{time.Date(2050, 1, 1, 0, 30, 0, 0, time.UTC), TagGeneralizedTime},
		// "decodes what encode wrote".
		{time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC), TagUTCTime},
	} {
		t.Run("encodes "+tc.at.Format(time.RFC3339)+" and decodes it back", func(t *testing.T) {
			t.Parallel()
			raw, err := asn1.Marshal(tc.at)
			if err != nil {
				t.Fatal(err)
			}
			n, err := Decoder{}.Decode(raw)
			if err != nil || n.Tag != tc.tag {
				t.Fatalf("node %#x, %v; want the tag %#x", n.Tag, err, tc.tag)
			}
			if got, err := Time(&n); err != nil || !got.Equal(tc.at) {
				t.Fatalf("Time = %v, %v; want %v", got, err, tc.at)
			}
		})
	}

	for _, tc := range []struct {
		name string
		tag  byte
		text string
	}{
		{"UTCTime without seconds", TagUTCTime, "2501010000Z"},
		{"UTCTime with a time zone offset", TagUTCTime, "250101000000+0100"},
		{"GeneralizedTime with fractional seconds", TagGeneralizedTime, "20250101000000.5Z"},
		{"a four-digit year in UTCTime", TagUTCTime, "20250101000000Z"},
		{"a day the month lacks", TagUTCTime, "250230000000Z"},
		{"an hour past 23", TagUTCTime, "250101240000Z"},
		{"month 00", TagUTCTime, "250001000000Z"},
		{"month 13", TagUTCTime, "251301000000Z"},
		{"day 00", TagUTCTime, "250100000000Z"},
		{"a minute past 59", TagUTCTime, "250101006000Z"},
		{"a second past 59", TagUTCTime, "250101000060Z"},
		{"another tag", 0x04, "250101000000Z"},
		// This module's own.
		{"no content", TagUTCTime, ""},
		{"a sign in place of a digit", TagUTCTime, "25010100000+Z"},
		{"February 29 of a common year", TagGeneralizedTime, "21000229000000Z"},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := Time(timeNode(tc.tag, tc.text)); err == nil {
				t.Fatalf("Time = %v, want an error", got)
			}
		})
	}

	t.Run("rejects a missing node", func(t *testing.T) {
		t.Parallel()
		if _, err := Time(nil); err == nil || !strings.Contains(err.Error(), "no time") {
			t.Fatalf("err = %v, want one that says there is no time", err)
		}
	})
}
