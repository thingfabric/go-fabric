// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to support/chip-testing/src/LightSwitchTestInstance.ts (matter.js) — pin lifts are followed function by function.

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/binding"
	"thingfabric.dev/go-fabric/client/interaction"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
)

// --light-switch (TESTING ONLY): an On/Off Light Switch for the binding
// certification cases (TC-BIND-2.1, TC-BIND-2.3), after matter.js's cert
// light switch (support/chip-testing/src/LightSwitchTestInstance.ts at
// effbe2151): the device type with its Binding server and OnOff client,
// whose entries the node's binding manager resolves (node.Node.Bindings),
// and the app-pipe command SendOnOffToBindings that has it send OnOff On or
// Off to every target its Binding attribute names — matter.js's
// backchannel sendOnOffToBindings (packages/testing/src/device/
// backchannel.ts:182-186), which the cases' trigger(dut, "on"|"off")
// sends (support/chip-testing/test/cert/tc-bind-support.ts:600-606).
//
// The flag turns on the node's client stack (node.Config.Client) the
// switch's unicast targets are reached through; group targets go out
// through the node's group sender. Off by default, so the daemon's
// composition — and the PICS slices and goldens the chip-tool leg holds it
// to — does not move.

// lightSwitchResolutionTimeout bounds the wait of a send for binding entries
// still without a peer (RESOLUTION_TIMEOUT, LightSwitchTestInstance.ts:38-39).
const lightSwitchResolutionTimeout = 30 * time.Second

// lightSwitchResolutionPoll is the poll of an unresolved entry
// (RESOLUTION_POLL, LightSwitchTestInstance.ts:41).
const lightSwitchResolutionPoll = 50 * time.Millisecond

// demoLightSwitch is the switch: its device, and the resolutions the
// node's binding manager reported for it (#resolved,
// LightSwitchTestInstance.ts:79-80).
type demoLightSwitch struct {
	dev    *device.OnOffLightSwitch
	logger *slog.Logger

	mu       sync.Mutex
	attached bool
	resolved map[resolutionKey]binding.Resolution
}

// resolutionKey is a resolution's source endpoint and entry.
type resolutionKey struct {
	source datatype.EndpointNumber
	entry  string
}

func newDemoLightSwitch(ctx context.Context, f *fleet, logger *slog.Logger) (*demoLightSwitch, error) {
	dev, err := device.NewOnOffLightSwitch(ctx, f.bridged("lightswitch", "Light Switch"))
	if err != nil {
		return nil, fmt.Errorf("light switch: %w", err)
	}
	return &demoLightSwitch{dev: dev, logger: logger, resolved: map[resolutionKey]binding.Resolution{}}, nil
}

// sendOnOff is #sendOnOffToBindings (LightSwitchTestInstance.ts:181-210):
// the command to every resolved target the switch's Binding attribute
// names for OnOff, each failure collected.
func (s *demoLightSwitch) sendOnOff(ctx context.Context, endpointID datatype.EndpointNumber, command string) error {
	if s == nil {
		return errors.New("SendOnOffToBindings needs --light-switch")
	}
	ep, ok := s.dev.EndpointNumber()
	if !ok {
		return errors.New("the light switch has no endpoint yet")
	}
	if endpointID != ep {
		return fmt.Errorf("endpoint %d is the light switch, not %d", ep, endpointID)
	}
	var cmd spec.RequestPayload
	switch command {
	case "on":
		cmd = onoff.OnRequest{}
	case "off":
		cmd = onoff.OffRequest{}
	default:
		return fmt.Errorf("SendOnOffToBindings: Command %q is neither on nor off", command)
	}
	targets, err := s.resolveTargets(ctx, ep)
	if err != nil {
		return err
	}
	var failures []error
	for _, r := range targets {
		s.logger.Info("lightswitch.send", slog.String("command", command), slog.String("kind", r.Kind.String()),
			slog.String("entry", entryKey(r.Entry)))
		if err := sendTo(ctx, r, cmd); err != nil {
			failures = append(failures, fmt.Errorf("OnOff.%s to binding target %s: %w", command, entryKey(r.Entry), err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("OnOff.%s: %d failures among %d targets: %w", command, len(failures), len(targets), errors.Join(failures...))
	}
	return nil
}

// sendTo invokes cmd on one resolved target: a client's endpoint through
// its interaction, a group through the group sender.
func sendTo(ctx context.Context, r binding.Resolution, cmd spec.RequestPayload) error {
	switch r.Kind {
	case binding.KindClient:
		res, err := r.Interaction.Invoke(ctx, r.Endpoint, cmd, interaction.InvokeOptions{})
		if err != nil {
			return err
		}
		if res.Status != contract.StatusSuccess {
			return fmt.Errorf("status %v", res.Status)
		}
		return nil
	case binding.KindGroup:
		return r.Group.Invoke(ctx, cmd)
	default:
		return fmt.Errorf("a %s binding is not one the switch sends to", r.Kind)
	}
}

// resolveTargets is #resolveTargets (LightSwitchTestInstance.ts:216-246):
// the resolutions of every entry for OnOff (or for no cluster), waiting
// until each resolved, at most [lightSwitchResolutionTimeout].
func (s *demoLightSwitch) resolveTargets(ctx context.Context, ep datatype.EndpointNumber) ([]binding.Resolution, error) {
	b := s.dev.Binding().Host()
	ok := b != nil
	s.mu.Lock()
	attached := s.attached
	s.mu.Unlock()
	if !ok || !attached {
		return nil, errors.New("the light switch has no binding manager")
	}
	deadline := time.Now().Add(lightSwitchResolutionTimeout)
	for {
		resolved := map[string]binding.Resolution{}
		s.mu.Lock()
		for k, r := range s.resolved {
			if k.source == ep {
				resolved[k.entry] = r
			}
		}
		s.mu.Unlock()
		var targets []binding.Resolution
		var unresolved []string
		for _, e := range b.Entries() {
			if e.Cluster != nil && *e.Cluster != onoff.ClusterID {
				continue
			}
			key := entryKey(e)
			if r, ok := resolved[key]; ok {
				targets = append(targets, r)
			} else {
				unresolved = append(unresolved, key)
			}
		}
		if len(unresolved) == 0 {
			return targets, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("no peer for the binding entries %s after %s", strings.Join(unresolved, ", "), lightSwitchResolutionTimeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lightSwitchResolutionPoll):
		}
	}
}

// entryKey makes two binding entries equal that lead to one target: the key
// has fabric, node, group, endpoint and cluster, empty where an entry has none
// ([mattercore.BindingKey]; entryKey, LightSwitchTestInstance.ts:65-68).
func entryKey(e bindingdef.TargetStruct) string { return mattercore.BindingKey(e) }

// attachLightSwitch observes the node's binding manager for the switch,
// as the cert light switch observes its BindingServer's established and
// removed events (LightSwitchTestInstance.ts:148-157). Observing is what
// has the manager resolve the entries at all: an entry nothing observes
// waits dormant (binding.Manager.OnEstablished).
func attachLightSwitch(s *demoLightSwitch, n *node.Node) {
	if s == nil || n.Bindings() == nil {
		return
	}
	m := n.Bindings()
	m.OnEstablished(func(r binding.Resolution) {
		s.mu.Lock()
		s.resolved[resolutionKey{r.SourceEndpoint, entryKey(r.Entry)}] = r
		s.mu.Unlock()
	})
	m.OnRemoved(func(r binding.Resolution) {
		k := resolutionKey{r.SourceEndpoint, entryKey(r.Entry)}
		s.mu.Lock()
		// Only the resolution it replaced: a later one for the same entry
		// stays (LightSwitchTestInstance.ts:152-157); a group resolution carries no peer to tell.
		if cur, ok := s.resolved[k]; ok && cur.Kind == r.Kind && cur.Peer == r.Peer {
			delete(s.resolved, k)
		}
		s.mu.Unlock()
	})
	s.mu.Lock()
	s.attached = true
	s.mu.Unlock()
}
