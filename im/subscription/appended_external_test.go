// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription_test

import "thingfabric.dev/go-fabric/im"

// appended is the record as log stamped it; the test's own log refuses none.
func appended(log *im.EventLog, rec im.EventRecord) im.EventRecord {
	stamped, ok := log.AppendRecord(rec)
	if !ok {
		panic("the event log refused a record")
	}
	return stamped
}
