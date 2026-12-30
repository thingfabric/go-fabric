// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"fmt"
	"time"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/schema"
)

// Limits are the capacity limits a host may set: the ones matter.js keeps
// configurable. Every other limit of the node is a constant, listed with its
// value on the limits page (docs/guides/limits.md). A zero field is the
// default its comment names; [Config.Validate] refuses a value outside the field's bound.
type Limits struct {
	// SupportedFabrics is OperationalCredentials' SupportedFabrics, the
	// number of fabrics the node admits (Core §11.18.5: 5 to 254); 0
	// is 5. matter.js
	// defaults it to 254 when unset (OperationalCredentialsServer.ts:
	// 86-90 at 2fc8945be, initialize), which cluster/core does too; the
	// facade keeps 5.
	SupportedFabrics uint8
	// MaxPathsPerInvoke is the most commands one InvokeRequest may carry:
	// the root BasicInformation advertises it, the PASE and CASE session
	// parameters carry it and the invoke path refuses a larger batch with
	// InvalidAction. 0 is im.DefaultMaxPathsPerInvoke (10), matter.js's
	// DEFAULT_MAX_PATHS_PER_INVOKE. Mirrors matter.js
	// basicInformation.maxPathsPerInvoke, which InteractionServer.ts:198
	// enforces.
	MaxPathsPerInvoke uint16
	// SubscriptionMaxInterval is the longest MaxInterval the node grants a
	// subscription: a subscriber asking for more is negotiated down to it,
	// never below its own MinIntervalFloor. Mirrors matter.js
	// network.subscriptionOptions.maxInterval (NetworkServer.ts:216,
	// applied in ServerSubscription.ts:317-347 at 2fc8945be). 0 is one
	// hour (subscription.DefaultMaxIntervalCeilingSeconds, matter.js's
	// MAX_INTERVAL_PUBLISHER_LIMIT and chip's publisher limit); matter.js
	// defaults to three minutes instead. Bound: whole seconds, 1 s to 1 h
	// (MAX_INTERVAL_PUBLISHER_LIMIT caps any larger value in matter.js).
	SubscriptionMaxInterval time.Duration
	// AccessControlEntriesPerFabric is AccessControl's attribute of that
	// name and the most entries one fabric's ACL may hold; a write beyond
	// it fails with ResourceExhausted. 0 is 4
	// (mattercore.DefaultAccessControlEntriesPerFabric, matter.js
	// AccessControlServer.ts:64-66). Bound: 4 to 65534.
	AccessControlEntriesPerFabric uint16
	// SubjectsPerAccessControlEntry is AccessControl's attribute of that
	// name and the most subjects one entry may name. 0 is 4
	// (AccessControlServer.ts:58-60). Bound: 4 to 65534.
	SubjectsPerAccessControlEntry uint16
	// TargetsPerAccessControlEntry is AccessControl's attribute of that
	// name and the most targets one entry may name. 0 is 4
	// (AccessControlServer.ts:61-63). Bound: 3 to 65534.
	TargetsPerAccessControlEntry uint16
	// MaxGroupsPerFabric is GroupKeyManagement's attribute of that name and
	// the most groups one fabric may hold; a group beyond it is refused
	// with ResourceExhausted. 0 is 22 (mattercore.DefaultMaxGroupsPerFabric,
	// matter.js GroupKeyManagementServer.ts:789 at 2fc8945be). Groupcast's
	// MaxMembershipCount and MaxMcastAddrCount follow it: twice the value, at
	// least 10. Bound: the attribute's uint16 range.
	MaxGroupsPerFabric uint16
	// MaxGroupKeysPerFabric is GroupKeyManagement's attribute of that name
	// and the most group key sets one fabric may hold, the IPK's implicit
	// key set 0 counted as one (GroupKeyManagementServer.ts:512-519 at 2fc8945be);
	// KeySetWrite beyond it fails with ResourceExhausted. 0 is 20
	// (mattercore.DefaultMaxGroupKeysPerFabric,
	// GroupKeyManagementServer.ts:788 at 2fc8945be). Bound: 1 to 65535.
	MaxGroupKeysPerFabric uint16
	// BDXAdditionalMrpDelay is the margin the node adds to a peer's MRP
	// base interval on the exchange of every inbound BDX transfer its BDX
	// responder accepts (an OTA requestor's image download); the backoff
	// amplifies it. Mirrors matter.js LimitsConfig.bdxAdditionalMrpDelay
	// (NetworkServer.ts:158-159 at 2fc8945be), the BDX class of the network
	// profile's MRP margins (NetworkProfile.ts:156-159), applied as the
	// exchange's peerAdditionalMrpDelay (BdxProtocol.ts:227-229). 0 adds
	// none. Bound: not negative (SoftwareUpdateManager.ts:66-76,
	// assertTransferOptions).
	BDXAdditionalMrpDelay time.Duration
}

// Access-control capacity bounds (Matter, access-control.element.ts:38-49
// at 2fc8945be).
const (
	minAccessControlEntriesPerFabric = 4
	minSubjectsPerAccessControlEntry = 4
	minTargetsPerAccessControlEntry  = 3
	maxAccessControlCapacity         = 65534
)

// validate returns one error per field outside its bound.
func (l Limits) validate() []error {
	var errs []error
	if v := l.SubscriptionMaxInterval; v != 0 {
		ceiling := time.Duration(subscription.DefaultMaxIntervalCeilingSeconds) * time.Second
		if v < time.Second || v > ceiling || v%time.Second != 0 {
			errs = append(errs, fmt.Errorf("node: Limits.SubscriptionMaxInterval %v is not whole seconds from 1s to %v", v, ceiling))
		}
	}
	if l.BDXAdditionalMrpDelay < 0 {
		errs = append(errs, fmt.Errorf("node: Limits.BDXAdditionalMrpDelay %v is negative", l.BDXAdditionalMrpDelay))
	}
	for _, f := range []struct {
		name     string
		v, lower uint16
	}{
		{"AccessControlEntriesPerFabric", l.AccessControlEntriesPerFabric, minAccessControlEntriesPerFabric},
		{"SubjectsPerAccessControlEntry", l.SubjectsPerAccessControlEntry, minSubjectsPerAccessControlEntry},
		{"TargetsPerAccessControlEntry", l.TargetsPerAccessControlEntry, minTargetsPerAccessControlEntry},
	} {
		if f.v != 0 && (f.v < f.lower || f.v > maxAccessControlCapacity) {
			errs = append(errs, fmt.Errorf("node: Limits.%s %d is outside %d to %d", f.name, f.v, f.lower, maxAccessControlCapacity))
		}
	}
	return errs
}

// subscriptionConfig is the subscription engine's configuration under l.
func (l Limits) subscriptionConfig(version *schema.VersionProfile, c Clock) subscription.Config {
	return subscription.Config{
		Version:                   version,
		MaxIntervalCeilingSeconds: uint16(l.SubscriptionMaxInterval / time.Second), //nolint:gosec // validate bounds it to one hour
		Clock:                     c,
	}
}

// accessControl is AccessControl's capacity under l.
func (l Limits) accessControl() mattercore.AccessControlLimits {
	return mattercore.AccessControlLimits{
		EntriesPerFabric: l.AccessControlEntriesPerFabric,
		SubjectsPerEntry: l.SubjectsPerAccessControlEntry,
		TargetsPerEntry:  l.TargetsPerAccessControlEntry,
	}
}
