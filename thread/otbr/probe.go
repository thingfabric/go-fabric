// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package otbr

import (
	"context"
	"errors"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// DefaultProbeTimeout is the probe's per-request timeout
// (OtbrRestProbe.ts:15).
const DefaultProbeTimeout = time.Second

// Capability is a border router's REST surface as [Probe] found it,
// matter.js's OtbrRestCapability (OtbrRestCapability.ts:16-29).
type Capability struct {
	BaseURL        string
	KeyFormat      KeyFormat
	ProbedAt       time.Time
	NetworkName    string
	ExtPANID       []byte
	DiagnosticsAPI DiagnosticsAPI
}

// Probe probes the border router cfg names for an OTBR REST surface
// (OtbrRestProbe.probe, OtbrRestProbe.ts:18-51): GET /node confirms the
// endpoint is an OTBR and reveals its key casing, then the diagnostics
// endpoints' statuses its flavour. A Port of 0 is [DefaultPort], a
// Timeout of 0 [DefaultProbeTimeout] (the probe's, not the client's
// default); cfg.Clock stamps ProbedAt. An endpoint that is not an OTBR or
// does not answer is ok false without an error; an error that is not the
// REST surface's is returned.
func Probe(ctx context.Context, cfg Config) (found Capability, ok bool, err error) {
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultProbeTimeout
	}
	c, err := NewClient(cfg)
	if err != nil {
		return Capability{}, false, err
	}
	found, err = c.capability(ctx, clock.Or(cfg.Clock))
	if _, miss := errors.AsType[*Error](err); miss { // OtbrRestProbe.ts:44-48
		return Capability{}, false, nil
	}
	return found, err == nil, err
}

func (c *Client) capability(ctx context.Context, clk clock.Clock) (Capability, error) {
	format, name, xp, err := c.ProbeNode(ctx)
	if err != nil {
		return Capability{}, err
	}
	api, err := c.DetectDiagnosticsAPI(ctx)
	if err != nil {
		return Capability{}, err
	}
	return Capability{BaseURL: c.BaseURL(), KeyFormat: format, ProbedAt: clk.Now(), NetworkName: name, ExtPANID: xp, DiagnosticsAPI: api}, nil
}
