// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light

import (
	"fmt"
	"testing"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
)

// TestColorOfAnotherMode: the attributes of the new mode after a switch, for
// colours over the whole range of the old mode, are the conversion functions'
// values; every other attribute stays.
func TestColorOfAnotherMode(t *testing.T) {
	t.Parallel()
	const hs, xy, ct = ColorModeHueSaturation, ColorModeXY, ColorModeColorTemperature
	for _, enhanced := range []bool{false, true} {
		features := ccdef.FeatureHueSaturation | ccdef.FeatureXy | ccdef.FeatureColorTemperature
		if enhanced {
			features |= ccdef.FeatureEnhancedHue
		}
		mode := hs
		s, err := New(Config{Features: features, MinMireds: 100, MaxMireds: 500, InitialMireds: 250, InitialColorMode: &mode, OnOff: alwaysOn{}})
		if err != nil {
			t.Fatal(err)
		}
		hue := func(st *colorState, deg, sat float64) {
			st.hue, st.saturation = hueAttribute(deg), saturationAttribute(sat)
			if enhanced {
				st.enhancedHue = uint16(st.hue) << 8
			}
		}
		check := func(st colorState, from, to ccdef.EnhancedColorModeEnum, convert func(st *colorState)) {
			t.Helper()
			st.mode, st.enhancedMode = from, from
			want, got := st, st
			convert(&want)
			s.switchColorMode(&got, from, to)
			if got != want {
				t.Errorf("enhanced %v, mode %d to %d of %+v:\n got %+v\nwant %+v", enhanced, from, to, st, got, want)
			}
		}
		stay := func(*colorState) {}
		base := colorState{hue: 7, saturation: 9, enhancedHue: 0x1234, x: 11, y: 13, mireds: 222}
		for h := 0; h <= maxHueValue; h += 2 {
			for sat := 0; sat <= maxSaturationValue; sat += 127 {
				st := base
				st.hue, st.saturation = uint8(h), uint8(sat)
				deg, part := float64(h)*360/254, float64(sat)/254
				check(st, hs, xy, func(st *colorState) { st.x, st.y = xyAttribute(ccdef.HSVToXY(deg, part)) })
				check(st, hs, ct, func(st *colorState) { s.setMireds(st, ccdef.HSVToMireds(deg, part)) })
				check(st, hs, hs, stay)
			}
		}
		for x := 0; x <= maxCIEXYValue; x += 4096 {
			for y := 0; y <= maxCIEXYValue; y += 4096 {
				st := base
				st.x, st.y = uint16(x), uint16(y)
				cx, cy := float64(x)/65536, float64(y)/65536
				check(st, xy, hs, func(st *colorState) { deg, sat := ccdef.XYToHSV(cx, cy); hue(st, deg, sat) })
				check(st, xy, ct, func(st *colorState) { s.setMireds(st, ccdef.XYToMireds(cx, cy)) })
				check(st, xy, xy, stay)
			}
		}
		// Below 50 and above 1000 mireds the colour temperature has no x/y.
		for _, mireds := range []uint16{0, 1, 40, 49, 50, 51, 100, 153, 250, 370, 500, 999, 1000, 1001, 1100, 0xFEFF} {
			st := base
			st.mireds = mireds
			check(st, ct, hs, func(st *colorState) {
				if deg, sat, ok := ccdef.MiredsToHSV(float64(mireds)); ok {
					hue(st, deg, sat)
				}
			})
			check(st, ct, xy, func(st *colorState) {
				if x, y, ok := ccdef.MiredsToXY(float64(mireds)); ok {
					st.x, st.y = xyAttribute(x, y)
				}
			})
			check(st, ct, ct, stay)
		}
		for _, from := range []ccdef.EnhancedColorModeEnum{hs, xy, ct} {
			t.Run(fmt.Sprintf("enhanced %v from %d", enhanced, from), func(t *testing.T) {
				st := base
				s.switchColorMode(&st, from, ColorModeEnhancedHueSaturation)
				if st != base {
					t.Errorf("ColorMode does not hold the enhanced hue mode, yet the switch to it gave %+v", st)
				}
			})
		}
	}
}

type alwaysOn struct{}

func (alwaysOn) OnOff() bool { return true }
