// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package der

import (
	"errors"
	"fmt"
	"time"
)

// The tags of the two time types.
const (
	TagUTCTime         = 0x17
	TagGeneralizedTime = 0x18
)

// ErrNoTime is a time that is not there: a nil node.
var ErrNoTime = errors.New("der: no time")

// Time reads a UTCTime or a GeneralizedTime in the one form each has in a
// certificate and a CRL (RFC 5280 §4.1.2.5): YYMMDDHHMMSSZ, a year below 50
// in the 2000s and any other in the 1900s, and YYYYMMDDHHMMSSZ, the year as it
// stands. A time without seconds, with a fraction of one or with a zone
// offset is an error, as is one that names no instant: a day its month lacks,
// a second 60. encoding/asn1 and crypto/x509 take some of these forms.
//
// Mirrors matter.js packages/general/src/codec/DerCodec.ts:291-318 at
// 2fc8945be (decodeDate).
func Time(n *Node) (time.Time, error) {
	if n == nil {
		return time.Time{}, ErrNoTime
	}
	text := n.Bytes
	yearDigits := 2
	if n.Tag == TagGeneralizedTime {
		yearDigits = 4
	} else if n.Tag != TagUTCTime {
		return time.Time{}, fmt.Errorf("der: tag %#02x is no time", n.Tag)
	}
	digits := yearDigits + 10
	if len(text) != digits+1 || text[digits] != 'Z' {
		return time.Time{}, errTimeForm(n)
	}
	for _, c := range text[:digits] {
		if c < '0' || c > '9' {
			return time.Time{}, errTimeForm(n)
		}
	}
	pair := func(i int) int { return int(text[i]-'0')*10 + int(text[i+1]-'0') }
	year := pair(0)
	switch {
	case yearDigits == 4:
		year = year*100 + pair(2)
	case year < 50:
		year += 2000
	default:
		year += 1900
	}
	f := func(i int) int { return pair(yearDigits + 2*i) }
	month, day, hour, minute, second := time.Month(f(0)), f(1), f(2), f(3), f(4)
	t := time.Date(year, month, day, hour, minute, second, 0, time.UTC)
	// time.Date carries a field out of its range into the next, so what does
	// not read back named no instant.
	if t.Month() != month || t.Day() != day || t.Hour() != hour || t.Minute() != minute || t.Second() != second {
		return time.Time{}, errTimeForm(n)
	}
	return t, nil
}

func errTimeForm(n *Node) error {
	return fmt.Errorf("der: %q is no time of the tag %#02x in the form of RFC 5280", n.Bytes, n.Tag)
}
