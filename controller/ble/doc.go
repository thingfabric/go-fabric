// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package ble is the commissioner's seam to Bluetooth LE (ADR 0024,
// decision 2): the interfaces a platform BLE stack implements
// ([Central], [Connection]), the scanner that turns Matter
// advertisements into commissionable devices ([Scanner]) and the
// commissioning channel that runs PASE over a BTP session to one
// peripheral ([Dial], [Channel]). It carries no dependency and opens no
// radio: the BlueZ implementation is the separate module
// thingfabric.dev/go-fabric/ble/bluez (ADR 0024, decision 3), an
// in-memory one is in ble/bletest.
//
// Its behaviour is that of matter.js at 0ceb202d: the scanner of
// packages/protocol/src/common/BleScanner.ts (records, deduplication by
// service data, aging, discoveries by identifier) over the advertisement
// codec of packages/protocol/src/codec/BtpCodec.ts, and the central's
// channel of packages/nodejs-ble/src/NobleBleChannel.ts (the BTP
// handshake over C1 and C2, the session's writes on C1, C2 data into the
// session, the disconnect by unsubscribing C2). The channel's
// renegotiation at the minimum segment size after a stall follows
// NobleBleChannel.ts at 862ad75f (BD-Matter-BTP-RenegotiationAfterStall).
//
// A BTP session is reliable, so the sessions on the channel's BLE route
// run no MRP (exchange.Session.UsesMRP; matter.js Ble.ts:38,
// Session.ts:368-369).
package ble
