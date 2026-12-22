// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import "context"

// energyMarketTestEventTrigger answers the CommodityPrice,
// ElectricalGridConditions, CommodityTariff and CommodityMetering test
// event triggers of the energy-market devices (fleet_energy_market.go);
// false for any other. control.go's testEventTrigger dispatch asks it
// after the other devices' handlers.
func (f *fleet) energyMarketTestEventTrigger(ctx context.Context, trigger uint64) bool {
	return f.energyTariff.testEventTrigger(ctx, trigger) || f.electricalMeter.testEventTrigger(ctx, trigger)
}
