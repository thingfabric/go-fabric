// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package light

import (
	"fmt"
	"slices"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// A command's fields reach the server as the generated request struct of
// the command (cluster/spec/colorcontrol), by value or by pointer
// ([specserver.RequestOf]): what the bridge decodes through the
// definition, with matter.js's TlvSchema checks and statuses, and what an
// in-process caller builds. Its values are checked against the field
// constraints and enums of color-control.element.ts — CONSTRAINT_ERROR, as
// matter.js's ValueValidator answers a request field out of range — so a
// request that bypassed the decoder is held to the same rules.

// requestOf is fields as the generated request T; any other payload, a
// nil *T included, is INVALID_COMMAND.
func requestOf[T any](fields any, name string) (T, error) {
	if r, ok := specserver.RequestOf[T](fields); ok {
		return r, nil
	}
	var zero T
	return zero, colorControlInvalidCommandErr(fmt.Sprintf("light: %s carried %T", name, fields))
}

// The field constraints of color-control.element.ts.
const (
	maxHueField        = 254   // Hue, "max 254"
	maxSaturationField = 254   // Saturation, "max 254"
	maxTransitionTime  = 65534 // TransitionTime (uint16), "max 65534"
	maxColorXY         = 65279 // ColorX / ColorY, "max 65279"
	maxMiredsField     = 65279 // ColorTemperatureMireds and the Move / Step bounds, "max 65279"
)

// checkMax refuses a field above its constraint.
func checkMax(cmd, field string, v, limit uint64) error {
	if v > limit {
		return colorControlConstraintErr(fmt.Sprintf("light: %s %s %d exceeds %d", cmd, field, v, limit))
	}
	return nil
}

// checkEnum refuses a value the enum does not define.
func checkEnum[T ~uint8](cmd, field string, v T, defined ...T) error {
	if !slices.Contains(defined, v) {
		return colorControlConstraintErr(fmt.Sprintf("light: %s %s %d is not defined", cmd, field, v))
	}
	return nil
}

func checkDirection(cmd string, d ccdef.DirectionEnum) error {
	return checkEnum(cmd, "Direction", d, ccdef.DirectionShortest, ccdef.DirectionLongest, ccdef.DirectionUp, ccdef.DirectionDown)
}

func checkMoveMode(cmd string, m ccdef.MoveModeEnum) error {
	return checkEnum(cmd, "MoveMode", m, ccdef.MoveModeStop, ccdef.MoveModeUp, ccdef.MoveModeDown)
}

func checkStepMode(cmd string, m ccdef.StepModeEnum) error {
	return checkEnum(cmd, "StepMode", m, ccdef.StepModeUp, ccdef.StepModeDown)
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func moveToHueFields(fields any) (ccdef.MoveToHueRequest, error) {
	r, err := requestOf[ccdef.MoveToHueRequest](fields, "MoveToHue")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkMax("MoveToHue", "Hue", uint64(r.Hue), maxHueField),
		checkDirection("MoveToHue", r.Direction),
		checkMax("MoveToHue", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime),
	)
}

func moveHueFields(fields any) (ccdef.MoveHueRequest, error) {
	r, err := requestOf[ccdef.MoveHueRequest](fields, "MoveHue")
	if err != nil {
		return r, err
	}
	return r, checkMoveMode("MoveHue", r.MoveMode)
}

func stepHueFields(fields any) (ccdef.StepHueRequest, error) {
	r, err := requestOf[ccdef.StepHueRequest](fields, "StepHue")
	if err != nil {
		return r, err
	}
	return r, checkStepMode("StepHue", r.StepMode)
}

func moveToSaturationFields(fields any) (ccdef.MoveToSaturationRequest, error) {
	r, err := requestOf[ccdef.MoveToSaturationRequest](fields, "MoveToSaturation")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkMax("MoveToSaturation", "Saturation", uint64(r.Saturation), maxSaturationField),
		checkMax("MoveToSaturation", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime),
	)
}

func moveSaturationFields(fields any) (ccdef.MoveSaturationRequest, error) {
	r, err := requestOf[ccdef.MoveSaturationRequest](fields, "MoveSaturation")
	if err != nil {
		return r, err
	}
	return r, checkMoveMode("MoveSaturation", r.MoveMode)
}

func stepSaturationFields(fields any) (ccdef.StepSaturationRequest, error) {
	r, err := requestOf[ccdef.StepSaturationRequest](fields, "StepSaturation")
	if err != nil {
		return r, err
	}
	return r, checkStepMode("StepSaturation", r.StepMode)
}

func moveToHueAndSaturationFields(fields any) (ccdef.MoveToHueAndSaturationRequest, error) {
	r, err := requestOf[ccdef.MoveToHueAndSaturationRequest](fields, "MoveToHueAndSaturation")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkMax("MoveToHueAndSaturation", "Hue", uint64(r.Hue), maxHueField),
		checkMax("MoveToHueAndSaturation", "Saturation", uint64(r.Saturation), maxSaturationField),
		checkMax("MoveToHueAndSaturation", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime),
	)
}

func moveToColorFields(fields any) (ccdef.MoveToColorRequest, error) {
	r, err := requestOf[ccdef.MoveToColorRequest](fields, "MoveToColor")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkMax("MoveToColor", "ColorX", uint64(r.ColorX), maxColorXY),
		checkMax("MoveToColor", "ColorY", uint64(r.ColorY), maxColorXY),
		checkMax("MoveToColor", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime),
	)
}

func moveColorFields(fields any) (ccdef.MoveColorRequest, error) {
	return requestOf[ccdef.MoveColorRequest](fields, "MoveColor")
}

func stepColorFields(fields any) (ccdef.StepColorRequest, error) {
	r, err := requestOf[ccdef.StepColorRequest](fields, "StepColor")
	if err != nil {
		return r, err
	}
	return r, checkMax("StepColor", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime)
}

func moveToColorTemperatureFields(fields any) (ccdef.MoveToColorTemperatureRequest, error) {
	r, err := requestOf[ccdef.MoveToColorTemperatureRequest](fields, "MoveToColorTemperature")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkMax("MoveToColorTemperature", "ColorTemperatureMireds", uint64(r.ColorTemperatureMireds), maxMiredsField),
		checkMax("MoveToColorTemperature", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime),
	)
}

func moveColorTemperatureFields(fields any) (ccdef.MoveColorTemperatureRequest, error) {
	r, err := requestOf[ccdef.MoveColorTemperatureRequest](fields, "MoveColorTemperature")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkMoveMode("MoveColorTemperature", r.MoveMode),
		checkMax("MoveColorTemperature", "ColorTemperatureMinimumMireds", uint64(r.ColorTemperatureMinimumMireds), maxMiredsField),
		checkMax("MoveColorTemperature", "ColorTemperatureMaximumMireds", uint64(r.ColorTemperatureMaximumMireds), maxMiredsField),
	)
}

func stepColorTemperatureFields(fields any) (ccdef.StepColorTemperatureRequest, error) {
	r, err := requestOf[ccdef.StepColorTemperatureRequest](fields, "StepColorTemperature")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkStepMode("StepColorTemperature", r.StepMode),
		checkMax("StepColorTemperature", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime),
		checkMax("StepColorTemperature", "ColorTemperatureMinimumMireds", uint64(r.ColorTemperatureMinimumMireds), maxMiredsField),
		checkMax("StepColorTemperature", "ColorTemperatureMaximumMireds", uint64(r.ColorTemperatureMaximumMireds), maxMiredsField),
	)
}

func enhancedMoveToHueFields(fields any) (ccdef.EnhancedMoveToHueRequest, error) {
	r, err := requestOf[ccdef.EnhancedMoveToHueRequest](fields, "EnhancedMoveToHue")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkDirection("EnhancedMoveToHue", r.Direction),
		checkMax("EnhancedMoveToHue", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime),
	)
}

func enhancedMoveHueFields(fields any) (ccdef.EnhancedMoveHueRequest, error) {
	r, err := requestOf[ccdef.EnhancedMoveHueRequest](fields, "EnhancedMoveHue")
	if err != nil {
		return r, err
	}
	return r, checkMoveMode("EnhancedMoveHue", r.MoveMode)
}

func enhancedStepHueFields(fields any) (ccdef.EnhancedStepHueRequest, error) {
	r, err := requestOf[ccdef.EnhancedStepHueRequest](fields, "EnhancedStepHue")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkStepMode("EnhancedStepHue", r.StepMode),
		checkMax("EnhancedStepHue", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime),
	)
}

func enhancedMoveToHueAndSaturationFields(fields any) (ccdef.EnhancedMoveToHueAndSaturationRequest, error) {
	r, err := requestOf[ccdef.EnhancedMoveToHueAndSaturationRequest](fields, "EnhancedMoveToHueAndSaturation")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkMax("EnhancedMoveToHueAndSaturation", "Saturation", uint64(r.Saturation), maxSaturationField),
		checkMax("EnhancedMoveToHueAndSaturation", "TransitionTime", uint64(r.TransitionTime), maxTransitionTime),
	)
}

func colorLoopSetFields(fields any) (ccdef.ColorLoopSetRequest, error) {
	r, err := requestOf[ccdef.ColorLoopSetRequest](fields, "ColorLoopSet")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkEnum("ColorLoopSet", "Action", r.Action, ccdef.ColorLoopActionDeactivate,
			ccdef.ColorLoopActionActivateFromColorLoopStartEnhancedHue, ccdef.ColorLoopActionActivateFromEnhancedCurrentHue),
		checkEnum("ColorLoopSet", "Direction", r.Direction, ccdef.ColorLoopDirectionDecrement, ccdef.ColorLoopDirectionIncrement),
	)
}

// stopMoveStepFields reads StopMoveStep's options; a call without fields
// uses none.
func stopMoveStepFields(fields any) (ccdef.StopMoveStepRequest, error) {
	if fields == nil {
		return ccdef.StopMoveStepRequest{}, nil
	}
	return requestOf[ccdef.StopMoveStepRequest](fields, "StopMoveStep")
}
