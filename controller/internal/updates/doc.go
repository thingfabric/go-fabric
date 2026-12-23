// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package updates is the controller's software-update manager: the
// consents, the update queue, the announcements and the OTA provider's
// update attempts. Only the controller builds and drives it; a host
// reaches it through controller.SoftwareUpdates, and its values and
// events are controller/softwareupdate's. Its behaviour is that of matter.js
// packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts
// and OtaAnnouncements.ts.
package updates
