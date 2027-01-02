// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import "context"

// DeviceGate is asked by the servers the stack mounts beside a bridged device's own
// before they run a request that has to reach the device: RecallScene, and every
// request that starts, changes or stops an identification (Identify, TriggerEffect, a
// write of IdentifyTime). An error refuses the request with its status
// ([StatusError]; FAILURE for any other error) and leaves the server's state as it was;
// nil lets it run.
//
// What the bridge keeps itself passes no gate: the scene table, the group membership,
// the Binding list, every read and every subscription. Nor do the device's own
// servers, for which the host answers.
//
// A gate is asked after the request itself was judged, and right before the device
// would hear of it: a device that goes away afterwards does not end a request that
// runs. It is called for each request, by several at once, and returns promptly. For
// Identify the server's IdentifyTime queue is held, so the rule of [IdentifyHandler]
// applies: a gate does not set IdentifyTime on the same server.
type DeviceGate func(ctx context.Context) error

// Ask is g's answer; a nil gate lets every request run.
func (g DeviceGate) Ask(ctx context.Context) error {
	if g == nil {
		return nil
	}
	return g(ctx)
}
