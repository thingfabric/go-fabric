// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package updates is the controller's software-update manager: the
// consents, the update queue, the announcements and the OTA provider's
// update attempts. Only the controller builds and drives it; a host
// reaches it through controller.SoftwareUpdates, and its values and
// events are controller/softwareupdate's.
package updates
