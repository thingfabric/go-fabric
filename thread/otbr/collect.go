// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/thread-br-client/src/otbr-rest/OtbrRestDiagnosticSource.ts (matter.js) — pin lifts are followed function by function.

package otbr

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/thread"
)

// The figures of a collection over the action API
// (DISCOVER_TASK_TIMEOUT_S to DEFAULT_RETRIES,
// OtbrRestDiagnosticSource.ts:53-70 at 2fc8945be), but for the last two.
const (
	discoverTaskSeconds   = 15
	diagnosticTaskSeconds = 10
	discoverMaxAgeSeconds = 30
	discoverMaxRetries    = 5
	discoverDeviceCount   = 64

	pollInterval    = 500 * time.Millisecond
	actionTimeout   = 15 * time.Second
	discoverTimeout = 20 * time.Second
	maxConcurrent   = 4
	deviceAttempts  = 3

	// maxDevices is how many devices of a border router's directory are
	// queried, maxSweep how long the border router is asked to query
	// devices; what it collected until then is read. matter.js sets no
	// bound to either.
	maxDevices = 256
	maxSweep   = 3 * time.Minute
)

// diagnosticTypes are the records asked of each device
// (OtbrRestDiagnosticSource.ts:36-51).
var diagnosticTypes = []string{
	"extAddress", "rloc16", "leaderData", "ipv6Addresses", "macCounters", "childTable", "route", "eui64",
	"version", "vendorName", "vendorModel", "vendorSwVersion", "threadStackVersion", "mleCounters",
}

// CollectDiagnostics reads the diagnostics of every device of the border
// router's network, over the flavour api. On [DiagnosticsAPILegacy] that is
// the snapshot of [Client.Diagnostics]; on [DiagnosticsAPICollection] the
// border router first drops the results it has, looks for the network's
// devices and queries each, a device that does not answer being left out;
// without a flavour it is an [*Error] of [CodeUnsupported]. The three requests
// of the collection flavour are the only ones the client changes something at
// the border router with, a [BorderRouter]'s aside. Of the records with one
// RLOC16 the first is kept, and one that names no device, with neither an
// extended address nor an RLOC16, is left out.
//
// The results are one state per border router, so concurrent calls share one
// collection, which runs until it is done or no caller is left.
func (c *Client) CollectDiagnostics(ctx context.Context, api DiagnosticsAPI) ([]thread.DiagnosticResponse, error) {
	return c.sweeps.share(ctx, func(ctx context.Context) ([]thread.DiagnosticResponse, error) {
		return c.collectOnce(ctx, api)
	})
}

// sweeps shares one running collection among its callers (#collect,
// OtbrRestDiagnosticSource.ts:201-222).
type sweeps struct {
	mu      sync.Mutex
	running *sweep
}

type sweep struct {
	callers int
	cancel  context.CancelFunc
	done    chan struct{} // closed when the collection returned
	nodes   []thread.DiagnosticResponse
	err     error
}

// share joins the running collection, or starts one with collect. The last
// caller to give up ends it and waits for its end; a caller that comes
// meanwhile waits for that too and starts anew.
func (s *sweeps) share(ctx context.Context, collect func(context.Context) ([]thread.DiagnosticResponse, error)) ([]thread.DiagnosticResponse, error) {
	s.mu.Lock()
	for s.running != nil && s.running.callers == 0 {
		ending := s.running.done
		s.mu.Unlock()
		select {
		case <-ending:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		s.mu.Lock()
	}
	if s.running == nil {
		run, cancel := context.WithCancel(context.WithoutCancel(ctx))
		started := &sweep{cancel: cancel, done: make(chan struct{})}
		s.running = started
		go func() {
			defer cancel()
			started.nodes, started.err = collect(run)
			s.mu.Lock()
			s.running = nil
			s.mu.Unlock()
			close(started.done)
		}()
	}
	joined := s.running
	joined.callers++
	s.mu.Unlock()
	select {
	case <-joined.done:
		return joined.nodes, joined.err
	case <-ctx.Done():
	}
	s.mu.Lock()
	joined.callers--
	last := joined.callers == 0
	s.mu.Unlock()
	if last {
		joined.cancel()
		<-joined.done
	}
	return nil, ctx.Err()
}

// collectOnce is #collectOnce (OtbrRestDiagnosticSource.ts:225-246).
func (c *Client) collectOnce(ctx context.Context, api DiagnosticsAPI) ([]thread.DiagnosticResponse, error) {
	var nodes []thread.DiagnosticResponse
	switch api {
	case DiagnosticsAPILegacy:
		var err error
		if nodes, err = c.Diagnostics(ctx); err != nil {
			return nil, err
		}
	case DiagnosticsAPICollection:
		entries, err := c.collectViaActions(ctx)
		if err != nil {
			return nil, err
		}
		nodes = translateEntries(entries, c.logger)
	default:
		return nil, &Error{Code: CodeUnsupported, Message: "the border router serves no diagnostics over REST"}
	}
	return dedupeByRloc16(nodes), nil
}

// collectViaActions is #collectViaActions (OtbrRestDiagnosticSource.ts:
// 252-315).
func (c *Client) collectViaActions(ctx context.Context) ([]json.RawMessage, error) {
	sweep, cancel := clock.WithTimeout(ctx, c.clock, maxSweep)
	defer cancel()
	// A border router that refuses the DELETE still answers the rest; its
	// older results are then among the new ones.
	if err := c.clearDiagnostics(sweep); err != nil {
		c.logger.Debug("otbr.diagnostics.clear_failed", slog.Any("err", err))
	}
	status, err := c.runAction(sweep, discoverTimeout, actionUpdateDeviceCollection, map[string]int{
		"maxAge": discoverMaxAgeSeconds, "maxRetries": discoverMaxRetries, "deviceCount": discoverDeviceCount, "timeout": discoverTaskSeconds,
	})
	if err != nil {
		return nil, err
	}
	if status != actionCompleted {
		c.logger.Debug("otbr.diagnostics.discovery_incomplete", slog.String("status", status))
	}
	devices, err := c.Devices(sweep)
	if err != nil {
		return nil, err
	}
	var addresses []string
	for _, d := range devices {
		if w, _ := asRecord[struct {
			ExtAddress text `json:"extAddress"`
		}](d); w.ExtAddress.ok {
			addresses = append(addresses, w.ExtAddress.value)
		}
	}
	if len(addresses) > maxDevices {
		c.logger.Warn("otbr.diagnostics.devices_left_out", slog.Int("count", len(addresses)), slog.Int("max", maxDevices))
		addresses = addresses[:maxDevices]
	}
	c.queryDevices(sweep, addresses)
	results, err := c.DiagnosticsCollection(ctx)
	if err == nil && len(results) == 0 && len(addresses) > 0 {
		c.logger.Warn("otbr.diagnostics.no_device_answered", slog.Int("count", len(addresses)))
	}
	return results, err
}

// queryDevices queries the devices, [maxConcurrent] at once, until ctx ends
// (runBounded, OtbrRestDiagnosticSource.ts:353-373).
func (c *Client) queryDevices(ctx context.Context, addresses []string) {
	next := make(chan string)
	var workers sync.WaitGroup
	for range min(maxConcurrent, len(addresses)) {
		workers.Go(func() {
			for address := range next {
				c.queryDevice(ctx, address)
			}
		})
	}
	for _, address := range addresses {
		select {
		case next <- address:
			continue
		case <-ctx.Done():
		}
		break
	}
	close(next)
	workers.Wait()
}

// queryDevice has the border router query one device, again when it did not
// complete (OtbrRestDiagnosticSource.ts:280-305).
func (c *Client) queryDevice(ctx context.Context, address string) {
	for attempt := 1; attempt <= deviceAttempts && ctx.Err() == nil; attempt++ {
		status, err := c.runAction(ctx, actionTimeout, actionGetNetworkDiagnostic, map[string]any{
			"destination": address, "types": diagnosticTypes, "timeout": diagnosticTaskSeconds,
		})
		if err == nil && status == actionCompleted {
			return
		}
		c.logger.Debug("otbr.diagnostics.device_unanswered", slog.String("device", address), slog.Int("attempt", attempt), slog.String("status", status), slog.Any("err", err))
	}
}

// The states a task ends in (isTerminal, OtbrRestActionRunner.ts:14-16
// of the same directory).
const (
	actionCompleted = "completed"
	actionStopped   = "stopped"
	actionFailed    = "failed"
)

// runAction starts a task and polls it until it ended, whose status it
// returns. timeout bounds the polling, not the result: a task a late poll
// finds ended has ended (runActionToCompletion, OtbrRestActionRunner.ts:18-61).
func (c *Client) runAction(ctx context.Context, timeout time.Duration, kind actionKind, attributes any) (string, error) {
	id, err := c.startAction(ctx, kind, attributes)
	if err != nil {
		return "", err
	}
	clk := clock.Or(c.clock)
	for deadline := clk.Monotonic() + timeout; ; {
		status, err := c.actionStatus(ctx, id)
		if err != nil {
			return "", err
		}
		if status == actionCompleted || status == actionStopped || status == actionFailed {
			return status, nil
		}
		if clk.Monotonic() >= deadline {
			return "", protocolError("the action %s did not end in %s (last status %q)", id, timeout, status)
		}
		if !clock.Sleep(clk, pollInterval, ctx.Done()) {
			return "", &Error{Code: CodeUnreachable, Message: "waiting for the action " + id, Cause: ctx.Err()}
		}
	}
}

// dedupeByRloc16 keeps the first record of an RLOC16 and every one that has an
// extended address alone (OtbrRestDiagnosticSource.ts:339-351). A record with
// neither, which matter.js keeps, is left out: nothing tells it from another
// or places it in the network.
func dedupeByRloc16(nodes []thread.DiagnosticResponse) []thread.DiagnosticResponse {
	seen := map[uint16]bool{}
	var out []thread.DiagnosticResponse
	for i := range nodes {
		if r := nodes[i].Rloc16; r != nil {
			if seen[*r] {
				continue
			}
			seen[*r] = true
		} else if len(nodes[i].ExtMACAddress) == 0 {
			continue
		}
		out = append(out, nodes[i])
	}
	return out
}
