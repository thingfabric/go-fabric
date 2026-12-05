// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"fmt"

	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// administratorCommissioningClusterID is AdministratorCommissioning (0x003C).
const administratorCommissioningClusterID datatype.ClusterID = 0x003C

// decodeOpenCommissioningWindowRequest reads OpenCommissioningWindow
// (AdministratorCommissioning 0x00) into the [wire.OpenWindowParams] the
// cluster server takes, following matter.js
// packages/model/src/standard/elements/administrator-commissioning.element.ts:
// [0] CommissioningTimeout uint16, [1] PakePasscodeVerifier octets,
// [2] Discriminator uint16 (above 0xFFF the handler's INVALID_COMMAND), [3] Iterations uint32, [4] Salt
// octets.
//
// Without it the command reached the server as the generic tag map, which
// it rejects with INVALID_COMMAND: no controller could open an enhanced
// commissioning window over the wire — the multi-admin share every
// ecosystem app offers. Found by the CHIP Python harness (TC-IDM-1.2 step
// 5, TC-CADMIN-*), whose controller opens one.
func decodeOpenCommissioningWindowRequest(dec *tlv.Decoder) (wire.OpenWindowParams, error) {
	const cmd = "OpenCommissioningWindow"
	var p wire.OpenWindowParams
	for {
		el, err := dec.Next()
		if err != nil {
			return p, fmt.Errorf("%s: %w", cmd, err)
		}
		if el.IsEndContainer {
			return p, nil
		}
		if el.IsContainer {
			if err := drainContainer(dec); err != nil {
				return p, fmt.Errorf("%s: %w", cmd, err)
			}
			continue
		}
		if el.Tag.Kind != tlv.TagKindContext {
			continue
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case 0:
			p.CommissioningTimeoutSeconds = uint16(el.Uint) //nolint:gosec // the definition held the width
		case 1:
			p.PAKEPasscodeVerifier = append([]byte(nil), el.Octets...)
		case 2:
			p.Discriminator = uint16(el.Uint) //nolint:gosec // the definition held the width
			// A discriminator above 0xFFF is the handler's
			// INVALID_COMMAND after the Busy checks (matter.js
			// AdministratorCommissioningServer.ts:92-97 at db021da0,
			// Discriminator with constraint "none" :42), not a
			// constraint error here.
		case 3:
			p.Iterations = uint32(el.Uint) //nolint:gosec // the definition held the width
		case 4:
			p.Salt = append([]byte(nil), el.Octets...)
		}
	}
}
