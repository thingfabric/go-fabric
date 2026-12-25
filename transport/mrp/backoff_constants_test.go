// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Copyright 2017 Nest Labs, Inc, Apache-2.0.

package mrp_test

import (
	"math"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestMRPBackoffThreshold_Chip pins MRPBackoffThreshold at exactly 1.6, the
// growth factor between two retransmissions: chip's
// MRP_BACKOFF_BASE_NUMERATOR over MRP_BACKOFF_BASE_DENOMINATOR, 16/10
// (ReliableMessageMgr.cpp:278-279 at 043d5633), and matter.js BACKOFF_BASE
// (MRP.ts:36 at effbe2151). chip's MRP_BACKOFF_THRESHOLD is another value,
// the offset of the exponent.
func TestMRPBackoffThreshold_Chip(t *testing.T) {
	t.Parallel()

	const want = 1.6
	if math.Abs(mrp.MRPBackoffThreshold-want) > 1e-9 {
		t.Errorf("MRPBackoffThreshold = %v, want %v (chip MRP_BACKOFF_BASE 16/10)", mrp.MRPBackoffThreshold, want)
	}
}

// TestMRPBackoffBase_Chip pins MRPBackoffBase at 300 ms, chip's default
// active retry interval CHIP_CONFIG_MRP_LOCAL_ACTIVE_RETRY_INTERVAL outside
// a Thread build (ReliableMessageProtocolConfig.h:57 at 043d5633). chip's
// MRP_BACKOFF_BASE is another value, the growth factor.
func TestMRPBackoffBase_Chip(t *testing.T) {
	t.Parallel()

	const want = 300 * time.Millisecond
	if mrp.MRPBackoffBase != want {
		t.Errorf("MRPBackoffBase = %v, want %v (chip CHIP_CONFIG_MRP_LOCAL_ACTIVE_RETRY_INTERVAL)", mrp.MRPBackoffBase, want)
	}
}

// TestMRPBackoffMargin_Chip pins MRPBackoffMargin at 1.1, matter.js
// BACKOFF_MARGIN (MRP.ts:42 at effbe2151). chip computes it as 1127/1024
// (MRP_BACKOFF_MARGIN_NUMERATOR, ReliableMessageMgr.cpp:275-276 at 043d5633).
func TestMRPBackoffMargin_Chip(t *testing.T) {
	t.Parallel()

	const want = 1.1
	if math.Abs(mrp.MRPBackoffMargin-want) > 1e-9 {
		t.Errorf("MRPBackoffMargin = %v, want %v (chip MRP_BACKOFF_MARGIN=1.1)", mrp.MRPBackoffMargin, want)
	}
}

// TestMRPBackoffJitterFactor_Chip pins MRPBackoffJitterFactor at 0.25: a
// wait grows by up to 25 % at random. matter.js BACKOFF_JITTER (MRP.ts:39 at
// effbe2151); chip adds a random byte over MRP_BACKOFF_JITTER_BASE, 1024
// (ReliableMessageMgr.cpp:273 at 043d5633).
func TestMRPBackoffJitterFactor_Chip(t *testing.T) {
	t.Parallel()

	const want = 0.25
	if math.Abs(mrp.MRPBackoffJitterFactor-want) > 1e-9 {
		t.Errorf("MRPBackoffJitterFactor = %v, want %v (chip MRP_BACKOFF_JITTER=0.25)", mrp.MRPBackoffJitterFactor, want)
	}
}

// TestMaxRetransmissions_Chip pins MaxRetransmissions at 4, chip's
// CHIP_CONFIG_RMP_DEFAULT_MAX_RETRANS (ReliableMessageProtocolConfig.h:160 at
// 043d5633). Matter Core Spec §4.12.8 counts the transmissions, five with
// the first one, as matter.js MAX_TRANSMISSIONS does (MRP.ts:33 at
// effbe2151).
func TestMaxRetransmissions_Chip(t *testing.T) {
	t.Parallel()

	const want = 4
	if mrp.MaxRetransmissions != want {
		t.Errorf("MaxRetransmissions = %d, want %d (chip CHIP_CONFIG_RMP_DEFAULT_MAX_RETRANS=4)", mrp.MaxRetransmissions, want)
	}
}

// TestMRPBackoffExponent_MaxZeroOnFirstRetransmit verifies that the
// exponent is zero for the first retransmit. chip offsets it by
// MRP_BACKOFF_THRESHOLD, 1, and floors it at zero
// (ReliableMessageMgr.cpp:294-297 at 043d5633), so the first re-send runs at
// the un-grown base interval. Without the offset it would wait
// 1.6 × 330 ms = 528 ms before jitter.
//
// This test asks [BackoffDuration] for the first retransmit with the
// largest jitter draw and asserts that its deadline does NOT grow beyond
// MRPBackoffBase×MRPBackoffMargin×(1+jitter).
func TestMRPBackoffExponent_MaxZeroOnFirstRetransmit(t *testing.T) {
	t.Parallel()

	// Upper bound on the first-retransmit window with maximum jitter:
	// base × margin × (1 + jitterFactor) = 300ms × 1.1 × 1.25 = 412.5 ms.
	// Any value greater than this indicates that the exponent is not zero
	// at the first retransmit.
	const firstRetransmitUpperBound = 413 * time.Millisecond

	maxJitter := func() float64 { return 0.999999 }
	if got := mrp.BackoffDuration(mrp.MRPBackoffBase, 1, maxJitter); got > firstRetransmitUpperBound {
		t.Fatalf("first retransmit waits %v, want at most %v (exponent not zero)", got, firstRetransmitUpperBound)
	}
	if first, initial := mrp.BackoffDuration(mrp.MRPBackoffBase, 1, maxJitter), mrp.BackoffDuration(mrp.MRPBackoffBase, 0, maxJitter); first != initial {
		t.Fatalf("first retransmit %v differs from the initial wait %v: the threshold grew too early", first, initial)
	}
}
