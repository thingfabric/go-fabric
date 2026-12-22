// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light

import "testing"

// TestFieldBoundsComeFromTheDefinition: every field the server holds to a
// bound has one in the generated definition (#176), so fieldMax never
// panics on a request.
func TestFieldBoundsComeFromTheDefinition(t *testing.T) {
	t.Parallel()
	for _, p := range [][2]string{
		{"EnhancedMoveToHue", "TransitionTime"},
		{"EnhancedMoveToHueAndSaturation", "Saturation"},
		{"EnhancedMoveToHueAndSaturation", "TransitionTime"},
		{"EnhancedStepHue", "TransitionTime"},
		{"MoveColorTemperature", "ColorTemperatureMaximumMireds"},
		{"MoveColorTemperature", "ColorTemperatureMinimumMireds"},
		{"MoveToColor", "ColorX"},
		{"MoveToColor", "ColorY"},
		{"MoveToColor", "TransitionTime"},
		{"MoveToColorTemperature", "ColorTemperatureMireds"},
		{"MoveToColorTemperature", "TransitionTime"},
		{"MoveToHue", "Hue"},
		{"MoveToHue", "TransitionTime"},
		{"MoveToHueAndSaturation", "Hue"},
		{"MoveToHueAndSaturation", "Saturation"},
		{"MoveToHueAndSaturation", "TransitionTime"},
		{"MoveToSaturation", "Saturation"},
		{"MoveToSaturation", "TransitionTime"},
		{"StepColor", "TransitionTime"},
		{"StepColorTemperature", "ColorTemperatureMaximumMireds"},
		{"StepColorTemperature", "ColorTemperatureMinimumMireds"},
		{"StepColorTemperature", "TransitionTime"},
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s.%s: %v", p[0], p[1], r)
				}
			}()
			if fieldMax(p[0], p[1]) == 0 {
				t.Errorf("%s.%s: bound 0", p[0], p[1])
			}
		}()
	}
}
