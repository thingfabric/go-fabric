// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	timesyncdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/node"
)

// --timesync-full: the root TimeSynchronization with the TimeZone (TZ),
// NTPClient (NTPC) and TimeSyncClient (TSC) features
// (node.TimeSynchronizationFeatures), for the TIMESYNC certification
// cases, which every one of them reads on endpoint 0. The features are a
// row of the "Ahead of matter.js" register, so the flag enables it too
// (timeSyncRow). Without the flag the root serves UTCTime and Granularity
// alone, as before.
//
// No time source is simulated: the node's UTC is the host clock (the
// config's PlatformTime is nil, connectedhomeip's default delegate), which
// SetUTCTime offsets; with the host clock as a source the time client
// never asks the trusted time source or an NTP server. NTPServer (NTPS)
// is not declared: the daemon runs no NTP server, and the feature states
// that the node has one.

// timeSyncRow is the "Ahead of matter.js" register row of the
// TimeSynchronization features (cluster/core/ahead.go), which
// --timesync-full enables.
const timeSyncRow = "BD-chip-TimeSynchronization-Features"

// timeSyncFeatures are the features --timesync-full declares.
const timeSyncFeatures = timesyncdef.FeatureTimeZone | timesyncdef.FeatureNtpClient | timesyncdef.FeatureTimeSyncClient

// timeSynchronization is node.Config.TimeSynchronization under
// --timesync-full; nil, the node's default, without it. The node keeps
// the features' state in its store (the config's Store is the node's).
func timeSynchronization(f flags) node.TimeSynchronization {
	if !f.timeSyncFull {
		return nil
	}
	return node.TimeSynchronizationFeatures{Features: timeSyncFeatures}
}
