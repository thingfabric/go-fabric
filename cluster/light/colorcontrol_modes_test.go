// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestColorOfAnotherMode: the attributes of the new mode after a switch, for
// colours over the whole range of the old mode, are the conversion functions'
// values; every other attribute stays.
func TestColorOfAnotherMode(t *testing.T) {
	t.Parallel()
	const hs, xy, ct = ColorModeHueSaturation, ColorModeXY, ColorModeColorTemperature
	const unknown = ccdef.EnhancedColorModeEnum(9)
	for _, enhanced := range []bool{false, true} {
		features := ccdef.FeatureHueSaturation | ccdef.FeatureXy | ccdef.FeatureColorTemperature
		if enhanced {
			features |= ccdef.FeatureEnhancedHue
		}
		mode := hs
		s, err := New(Config{Version: versiontest.Profile(), Features: features, MinMireds: 100, MaxMireds: 500, InitialMireds: 250, InitialColorMode: &mode, OnOff: alwaysOn{}})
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
			s.showIn(&got, to)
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
				check(st, hs, xy, func(st *colorState) { x, y := ccdef.HSVToXY(deg, part); st.x, st.y = xyAttribute(x), xyAttribute(y) })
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
		// Outside 1000 K to 20009 K the colour temperature has no x/y.
		for mireds := range uint16(1100) {
			st := base
			st.mireds = mireds
			check(st, ct, hs, func(st *colorState) {
				if deg, sat, ok := ccdef.MiredsToHSV(float64(mireds)); ok {
					hue(st, deg, sat)
				}
			})
			check(st, ct, xy, func(st *colorState) {
				if x, y, ok := ccdef.MiredsToXY(float64(mireds)); ok {
					st.x, st.y = xyAttribute(x), xyAttribute(y)
				}
			})
			check(st, ct, ct, stay)
		}
		// ColorMode holds neither the enhanced hue mode nor an unknown one.
		for _, known := range []ccdef.EnhancedColorModeEnum{hs, xy, ct} {
			for _, other := range []ccdef.EnhancedColorModeEnum{ColorModeEnhancedHueSaturation, unknown} {
				check(base, known, other, stay)
				check(base, other, known, stay)
			}
		}
	}
}

// TestColorAttributeBorders: a colour value outside its attribute's range
// is cropped, a half rounds up, and one that is no number is 0, except a
// colour temperature, which stays.
func TestColorAttributeBorders(t *testing.T) {
	t.Parallel()
	nan, inf := math.NaN(), math.Inf(1)
	for _, c := range []struct {
		deg, sat, xy float64
		hue, satAttr uint8
		xyAttr       uint16
	}{
		{0, 0, 0, 0, 0, 0},
		{-1, -1, -1, 0, 0, 0},
		{360, 1, 1, 254, 254, 0xFEFF},
		{inf, inf, inf, 254, 254, 0xFEFF},
		{-inf, -inf, -inf, 0, 0, 0},
		{nan, nan, nan, 0, 0, 0},
		{180, 0.5, 0.5, 127, 127, 0x8000},
		{90, 0.25, 0.5 / 65536, 64, 64, 1}, // 63.5, 63.5 and 0.5
		{120, 1.0 / 3, 1.0 / 3, 85, 85, 21845},
		{359, 0.999, 65279.4 / 65536, 253, 254, 0xFEFF},
	} {
		if hue, sat, xy := hueAttribute(c.deg), saturationAttribute(c.sat), xyAttribute(c.xy); hue != c.hue || sat != c.satAttr || xy != c.xyAttr {
			t.Errorf("%v degrees, saturation %v, x %v: %d, %d, %d; want %d, %d, %d", c.deg, c.sat, c.xy, hue, sat, xy, c.hue, c.satAttr, c.xyAttr)
		}
	}
	s, err := New(Config{Version: versiontest.Profile(), Features: ccdef.FeatureColorTemperature, MinMireds: 100, MaxMireds: 500, InitialMireds: 250, OnOff: alwaysOn{}})
	if err != nil {
		t.Fatal(err)
	}
	for v, want := range map[float64]uint16{-inf: 100, 99.9: 100, 100: 100, 250.9: 250, 500: 500, 501: 500, inf: 500} {
		st := colorState{mireds: 222}
		s.setMireds(&st, v)
		if st.mireds != want {
			t.Errorf("%v mireds: %d, want %d", v, st.mireds, want)
		}
	}
	st := colorState{mireds: 222}
	s.setMireds(&st, nan)
	if st.mireds != 222 {
		t.Errorf("a colour temperature that is no number: %d, want it left at 222", st.mireds)
	}
}

// TestModeSwitchReports: what the listeners see of a switch between any two
// colour modes, change by change, and the attributes afterwards. The host's
// writer is not called: the light looks the same.
func TestModeSwitchReports(t *testing.T) {
	t.Parallel()
	const hs, xy, ct, eh = ColorModeHueSaturation, ColorModeXY, ColorModeColorTemperature, ColorModeEnhancedHueSaturation
	for _, c := range []struct {
		from, to ccdef.EnhancedColorModeEnum
		want     string
	}{
		{hs, hs, "hue 100/0xff34 sat 200 x 20000 y 30000 mireds 222 mode 0/0"},
		{hs, xy, "command [3 4 8 16385]; hue 100/0xff34 sat 200 x 11812 y 38148 mireds 222 mode 1/1"},
		{hs, ct, "command [7 8 16385]; hue 100/0xff34 sat 200 x 20000 y 30000 mireds 115 mode 2/2"},
		{hs, eh, "command [16384]; command [16385]; hue 100/0x6400 sat 200 x 20000 y 30000 mireds 222 mode 0/3"},
		{xy, hs, "command [0 1 8 16384 16385]; hue 72/0x4800 sat 92 x 20000 y 30000 mireds 222 mode 0/0"},
		{xy, xy, "hue 100/0xff34 sat 200 x 20000 y 30000 mireds 222 mode 1/1"},
		{xy, ct, "command [7 8 16385]; hue 100/0xff34 sat 200 x 20000 y 30000 mireds 161 mode 2/2"},
		{xy, eh, "command [0 1 8 16384 16385]; command [16385]; hue 72/0x4800 sat 92 x 20000 y 30000 mireds 222 mode 0/3"},
		{ct, hs, "command [0 1 8 16384 16385]; hue 31/0x1f00 sat 46 x 20000 y 30000 mireds 222 mode 0/0"},
		{ct, xy, "command [3 4 8 16385]; hue 100/0xff34 sat 200 x 23645 y 23825 mireds 222 mode 1/1"},
		{ct, ct, "hue 100/0xff34 sat 200 x 20000 y 30000 mireds 222 mode 2/2"},
		{ct, eh, "command [0 1 8 16384 16385]; command [16385]; hue 31/0x1f00 sat 46 x 20000 y 30000 mireds 222 mode 0/3"},
		{eh, hs, "command [0]; command [16385]; hue 254/0xff34 sat 200 x 20000 y 30000 mireds 222 mode 0/0"},
		{eh, xy, "command [3 4 8 16385]; hue 100/0xff34 sat 200 x 11812 y 38148 mireds 222 mode 1/1"},
		{eh, ct, "command [7 8 16385]; hue 100/0xff34 sat 200 x 20000 y 30000 mireds 115 mode 2/2"},
		{eh, eh, "hue 100/0xff34 sat 200 x 20000 y 30000 mireds 222 mode 0/3"},
	} {
		mode := hs
		s, err := New(Config{
			Version:   versiontest.Profile(),
			Features:  ccdef.FeatureHueSaturation | ccdef.FeatureEnhancedHue | ccdef.FeatureXy | ccdef.FeatureColorTemperature,
			MinMireds: 100, MaxMireds: 500, InitialMireds: 250, InitialColorMode: &mode, OnOff: alwaysOn{},
		})
		if err != nil {
			t.Fatal(err)
		}
		s.SetColorWriter(noColor{t})
		s.st = colorState{
			mode: colorModeOf(c.from), enhancedMode: c.from,
			hue: 100, saturation: 200, enhancedHue: 0xFF34, x: 20000, y: 30000, mireds: 222,
		}
		var got strings.Builder
		s.OnAttributeChange(func(_ context.Context, change contract.Change) {
			fmt.Fprintf(&got, "%v %v; ", change.Origin, change.Attributes)
		})
		s.setEnhancedColorMode(contract.WithOrigin(context.Background(), contract.OriginCommand), c.to)
		s.changes.Lock(&s.mu).Unlock()
		st := s.state()
		fmt.Fprintf(&got, "hue %d/%#x sat %d x %d y %d mireds %d mode %d/%d", st.hue, st.enhancedHue, st.saturation, st.x, st.y, st.mireds, st.mode, st.enhancedMode)
		if got.String() != c.want {
			t.Errorf("mode %d to %d:\n got %s\nwant %s", c.from, c.to, got.String(), c.want)
		}
	}
}

// noColor is a host that must not be asked for a colour.
type noColor struct{ t *testing.T }

func (n noColor) SetColor(_ context.Context, c ccdef.Color) error {
	n.t.Errorf("the switch wrote %+v to the host", c)
	return nil
}

type alwaysOn struct{}

func (alwaysOn) OnOff() bool { return true }
