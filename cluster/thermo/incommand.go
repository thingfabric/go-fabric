// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo

import (
	"context"
	"errors"

	"thingfabric.dev/go-fabric/internal/hostcall"
)

// ErrInCommand is the refusal of what would wait for the write or command
// the host is being asked about: a write, a command,
// [ThermostatServer.SetPresets], [ThermostatServer.SetActivePresetHandle],
// [ThermostatServer.ActivatePreset], [ThermostatServer.SetAbsoluteSetpointLimit]
// or a [ThermostatServer.SetAttributes] with one of the two preset
// attributes, sent with the context of a call the server makes to the
// [Sink], the [thermostat.SchedulePort], the [thermostat.PresetStore] or the
// [SuggestionStore]. The write or command waits for that call. The server
// knows it by the call's context: under another one it does wait, and
// neither returns. Once the call returned, its context is any other. A change
// listener is not refused: it is told once the queue is free
// ([ThermostatServer.OnAttributeChange]).
var ErrInCommand = errors.New("thermo: sent from inside the host's call of a running thermostat write or command, which it would wait for")

// inCall runs call, a call to a host's port made while the server's queue is
// held, with ctx marked as inside it (internal/hostcall.ForCommand). What the
// device reports meanwhile does not wait for it ([cluster.AttributeChanges.CallPort]).
func (s *ThermostatServer) inCall(ctx context.Context, call func(ctx context.Context) error) error {
	ctx, end := hostcall.ForCommand(ctx, s)
	defer end()
	return s.changes.CallPort(ctx, call)
}
