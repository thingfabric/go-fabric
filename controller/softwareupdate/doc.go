// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package softwareupdate is the controller's OTA push: matter.js's
// SoftwareUpdateManager and OtaAnnouncements
// (packages/node/src/behavior/system/software-update/ at 2fc8945be) and the
// storage half of its DclOtaUpdateService
// (packages/protocol/src/dcl/DclOtaUpdateService.ts).
//
// The manager itself is the controller's (controller/internal/updates,
// built from controller.Config.OTA, driven through
// controller.SoftwareUpdates): it keeps the update queue of the
// controller's commissioned nodes, checks the ledgers and the stored
// images ([Images]) for updates, queues an update it holds a consent for,
// announces the provider to one node at a time, two hours at most per node (AnnounceOTAProvider,
// reason UpdateAvailable), follows the update's status through the
// provider, and detects the outcome — the new version, a reboot into the
// old one, a resubscription after a restart that did not apply — arming
// the reboot re-subscription of client/peer (RebootResubscribeArmer) while
// the node applies. This package holds what a host handles of it: the
// image store, the targets, consents and queue entries, the check policy
// and the [UpdateEvent]s.
//
// The provider itself is the device side's: matter.js serves it from the
// controller's own ServerNode, and the controller of this module mounts
// the same server (cluster/core.OTAProvider) at controller.OTAProviderEndpoint
// of its own endpoint tree, served under the controller's one operational
// identity, with the manager as its image source, consent and apply policy
// and the observer of its statuses (controller.Config.OTA). There is no
// second provider implementation and no second node.
package softwareupdate
