// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light

import (
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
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
	return zero, spec.Errorf(contract.StatusInvalidCommand, "light: %s carried %T", name, fields)
}

// fieldMax is the bound of the constraint of field in the request of the
// command called cmd, read from the generated definition. It panics when
// the definition carries no such bound: every call names a bounded field
// ([TestFieldBoundsComeFromTheDefinition]).
func (s *ColorControlServer) fieldMax(cmd, field string) int64 {
	fields := ccdef.Definition(s.profile).CommandByName(cmd).Fields
	return fields[slices.IndexFunc(fields, func(f spec.Field) bool { return f.Name == field })].Constraint.Max.Int
}

// checkMax refuses a field above its constraint.
func (s *ColorControlServer) checkMax(cmd, field string, v uint16) error {
	if limit := s.fieldMax(cmd, field); int64(v) > limit {
		return spec.Errorf(contract.StatusConstraintError, "light: %s %s %d exceeds %d", cmd, field, v, limit)
	}
	return nil
}

// checkEnum refuses a value that is none of the enum's.
func checkEnum[T ~uint8](cmd, field string, v T, defined ...T) error {
	if !slices.Contains(defined, v) {
		return spec.Errorf(contract.StatusConstraintError, "light: %s %s %d is not defined", cmd, field, v)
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

func (s *ColorControlServer) moveToHueFields(fields any) (ccdef.MoveToHueRequest, error) {
	r, err := requestOf[ccdef.MoveToHueRequest](fields, "MoveToHue")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		s.checkMax("MoveToHue", "Hue", uint16(r.Hue)),
		checkDirection("MoveToHue", r.Direction),
		s.checkMax("MoveToHue", "TransitionTime", r.TransitionTime),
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

func (s *ColorControlServer) moveToSaturationFields(fields any) (ccdef.MoveToSaturationRequest, error) {
	r, err := requestOf[ccdef.MoveToSaturationRequest](fields, "MoveToSaturation")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		s.checkMax("MoveToSaturation", "Saturation", uint16(r.Saturation)),
		s.checkMax("MoveToSaturation", "TransitionTime", r.TransitionTime),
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

func (s *ColorControlServer) moveToHueAndSaturationFields(fields any) (ccdef.MoveToHueAndSaturationRequest, error) {
	r, err := requestOf[ccdef.MoveToHueAndSaturationRequest](fields, "MoveToHueAndSaturation")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		s.checkMax("MoveToHueAndSaturation", "Hue", uint16(r.Hue)),
		s.checkMax("MoveToHueAndSaturation", "Saturation", uint16(r.Saturation)),
		s.checkMax("MoveToHueAndSaturation", "TransitionTime", r.TransitionTime),
	)
}

func (s *ColorControlServer) moveToColorFields(fields any) (ccdef.MoveToColorRequest, error) {
	r, err := requestOf[ccdef.MoveToColorRequest](fields, "MoveToColor")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		s.checkMax("MoveToColor", "ColorX", r.ColorX),
		s.checkMax("MoveToColor", "ColorY", r.ColorY),
		s.checkMax("MoveToColor", "TransitionTime", r.TransitionTime),
	)
}

func moveColorFields(fields any) (ccdef.MoveColorRequest, error) {
	return requestOf[ccdef.MoveColorRequest](fields, "MoveColor")
}

func (s *ColorControlServer) stepColorFields(fields any) (ccdef.StepColorRequest, error) {
	r, err := requestOf[ccdef.StepColorRequest](fields, "StepColor")
	if err != nil {
		return r, err
	}
	return r, s.checkMax("StepColor", "TransitionTime", r.TransitionTime)
}

func (s *ColorControlServer) moveToColorTemperatureFields(fields any) (ccdef.MoveToColorTemperatureRequest, error) {
	r, err := requestOf[ccdef.MoveToColorTemperatureRequest](fields, "MoveToColorTemperature")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		s.checkMax("MoveToColorTemperature", "ColorTemperatureMireds", r.ColorTemperatureMireds),
		s.checkMax("MoveToColorTemperature", "TransitionTime", r.TransitionTime),
	)
}

func (s *ColorControlServer) moveColorTemperatureFields(fields any) (ccdef.MoveColorTemperatureRequest, error) {
	r, err := requestOf[ccdef.MoveColorTemperatureRequest](fields, "MoveColorTemperature")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkMoveMode("MoveColorTemperature", r.MoveMode),
		s.checkMax("MoveColorTemperature", "ColorTemperatureMinimumMireds", r.ColorTemperatureMinimumMireds),
		s.checkMax("MoveColorTemperature", "ColorTemperatureMaximumMireds", r.ColorTemperatureMaximumMireds),
	)
}

func (s *ColorControlServer) stepColorTemperatureFields(fields any) (ccdef.StepColorTemperatureRequest, error) {
	r, err := requestOf[ccdef.StepColorTemperatureRequest](fields, "StepColorTemperature")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkStepMode("StepColorTemperature", r.StepMode),
		s.checkMax("StepColorTemperature", "TransitionTime", r.TransitionTime),
		s.checkMax("StepColorTemperature", "ColorTemperatureMinimumMireds", r.ColorTemperatureMinimumMireds),
		s.checkMax("StepColorTemperature", "ColorTemperatureMaximumMireds", r.ColorTemperatureMaximumMireds),
	)
}

func (s *ColorControlServer) enhancedMoveToHueFields(fields any) (ccdef.EnhancedMoveToHueRequest, error) {
	r, err := requestOf[ccdef.EnhancedMoveToHueRequest](fields, "EnhancedMoveToHue")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkDirection("EnhancedMoveToHue", r.Direction),
		s.checkMax("EnhancedMoveToHue", "TransitionTime", r.TransitionTime),
	)
}

func enhancedMoveHueFields(fields any) (ccdef.EnhancedMoveHueRequest, error) {
	r, err := requestOf[ccdef.EnhancedMoveHueRequest](fields, "EnhancedMoveHue")
	if err != nil {
		return r, err
	}
	return r, checkMoveMode("EnhancedMoveHue", r.MoveMode)
}

func (s *ColorControlServer) enhancedStepHueFields(fields any) (ccdef.EnhancedStepHueRequest, error) {
	r, err := requestOf[ccdef.EnhancedStepHueRequest](fields, "EnhancedStepHue")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		checkStepMode("EnhancedStepHue", r.StepMode),
		s.checkMax("EnhancedStepHue", "TransitionTime", r.TransitionTime),
	)
}

func (s *ColorControlServer) enhancedMoveToHueAndSaturationFields(fields any) (ccdef.EnhancedMoveToHueAndSaturationRequest, error) {
	r, err := requestOf[ccdef.EnhancedMoveToHueAndSaturationRequest](fields, "EnhancedMoveToHueAndSaturation")
	if err != nil {
		return r, err
	}
	return r, firstErr(
		s.checkMax("EnhancedMoveToHueAndSaturation", "Saturation", uint16(r.Saturation)),
		s.checkMax("EnhancedMoveToHueAndSaturation", "TransitionTime", r.TransitionTime),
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
