// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import "errors"

// ErrInCommand is the refusal of what would wait for the operation a
// [dem.DemManager] is being asked about: a command of DeviceEnergyManagement,
// [DeviceEnergyManagementServer.SetOptOutState] or a
// [DeviceEnergyManagementServer.SetAttributes] with OptOutState, sent with the
// context of a manager's hook. The operation waits for the hook. The server
// knows it by the hook's context: under another one it does wait, and neither
// returns. Once the hook returned, its context is any other.
var ErrInCommand = errors.New("energy: sent from inside a manager's hook of a running DeviceEnergyManagement operation, which it would wait for")
