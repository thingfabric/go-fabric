// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// HookError is the refusal of a declaration's hook (OnWrite, a
// Handle<Command>) by the cluster's server, naming the cluster and the
// hook; nil for nil.
func HookError(cluster, hook string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s %s: %w", cluster, hook, err)
}

// ClusterDeclaration is one cluster's declaration on a device in the form
// the device kit applies it: what a generated <cluster>def.Declare states,
// untyped, and what the kit's per-cluster option (device.HostServer)
// states. The kit merges the
// declarations of one cluster into one; it is the kit's form, not one a
// host writes.
//
// The elements a declaration serves follow matter.js's rule: an optional
// attribute with a value is supported, an optional command with an
// implementation is (packages/node/src/behavior/cluster/ValidatedElements.ts:251-252,
// :270-278 for attributes; :301-318 for commands).
type ClusterDeclaration struct {
	// Cluster is the cluster id.
	Cluster datatype.ClusterID
	// Features is the FeatureMap selection, when HasFeatures; without it
	// the device type's.
	Features    uint32
	HasFeatures bool
	// Initial are attribute values the server starts with, over the
	// device type's defaults; each optional attribute among them is
	// served.
	Initial map[datatype.AttributeID]any
	// Elements are optional attributes, commands and events served beyond
	// the ones the device type mandates (Features unused).
	Elements Selection
	// Server is the host's own server for the cluster, in place of the
	// kit's default.
	Server contract.ClusterServer
	// Transitions runs the server's commands as transitions over time
	// (LevelControl, ColorControl; ADR 0014), where false applies the
	// target at once.
	Transitions bool
	// Attach installs the declaration's hooks — the write veto and the
	// command handlers — on the server once it is built; nil installs
	// none.
	Attach func(srv contract.ClusterServer) error
	// Ports is the typed declaration the host ports are read from by the
	// kit's default server for the cluster; nil states none.
	Ports any
	// KitOnly reports that the declaration states something only the kit's
	// server takes: a host port or a setting of that server. It asks for
	// that server, and is refused beside the host's own.
	KitOnly bool
}
