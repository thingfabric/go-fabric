// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package changetest is test support for one rule of the cluster servers: a
// value set to what it is is no change. Nothing is reported for it and the
// DataVersion stays (matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1672-1673,
// :1692-1696 at effbe2151).
package changetest

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// Repeat runs op twice and fails the test when the second run, which sets
// what the first one set, tells the change listeners of srv anything or
// moves its DataVersion. srv implements [contract.AttributeChangeNotifier],
// [contract.ClusterDataVersion] or both.
func Repeat(tb testing.TB, srv any, op func()) {
	tb.Helper()
	op()
	var told []datatype.AttributeID
	notifier, notifies := srv.(contract.AttributeChangeNotifier)
	versioned, counts := srv.(contract.ClusterDataVersion)
	if !notifies && !counts {
		tb.Fatalf("%T has neither change listeners nor a DataVersion", srv)
	}
	if notifies {
		defer notifier.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Attributes...) })()
	}
	var before datatype.DataVersion
	if counts {
		before = versioned.MatterDataVersion()
	}
	op()
	if len(told) > 0 {
		tb.Errorf("set to the value it had, %T told of 0x%04X", srv, told)
	}
	if counts {
		if n := versioned.MatterDataVersion() - before; n != 0 {
			tb.Errorf("set to the value it had, %T moved its DataVersion by %d", srv, n)
		}
	}
}
