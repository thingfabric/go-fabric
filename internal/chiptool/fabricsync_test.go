// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2022-2026 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/secure/setup"
)

// The family cases that ask an operator to act on the DUT: ECOINFO, CCTRL and
// MCORE_FS, whose DUT is the daemon with --fabric-sync-sim
// (examples/reference-bridge/fabric_sync.go). The scripts discard the input at
// a prompt and check for themselves what the DUT then shows, so an Enter
// without the act would fail the case; an act that failed ends it here, with
// the reason (prompts_test.go).

// dutOperator is the operator at the DUT of a case.
type dutOperator struct {
	t    *testing.T
	h    *harness
	work string
	// dut is the running daemon.
	dut func() *bridgeProcess
}

// casePrompts are the prompts of a case and what the operator does at each.
var casePrompts = map[string]func(*dutOperator) []promptHandler{
	"CCTRL/2.2":    func(o *dutOperator) []promptHandler { return []promptHandler{o.approves(2)} },
	"CCTRL/2.3":    func(o *dutOperator) []promptHandler { return []promptHandler{o.approves(1)} },
	"MCORE_FS/1.1": func(o *dutOperator) []promptHandler { return []promptHandler{o.approves(1)} },
	"MCORE_FS/1.2": func(o *dutOperator) []promptHandler {
		return []promptHandler{o.pairs("2", `^Using the DUT vendor's provided interface, commission the ICD device`)}
	},
	"MCORE_FS/1.3": func(o *dutOperator) []promptHandler {
		return []promptHandler{o.pairs("commission", `^Commission TH_SERVER_NO_UID on DUT`)}
	},
	"MCORE_FS/1.4": func(o *dutOperator) []promptHandler {
		return []promptHandler{
			{step: "4", match: regexp.MustCompile(`^Commission TH_FSA's aggregator on DUT`), min: 1, max: 1, answer: o.command("FabricSyncAddBridge", promptCode)},
			{step: "5", match: regexp.MustCompile(`^Synchronize endpoint from TH_FSA's aggregator to DUT`), min: 1, max: 1, answer: o.command("FabricSyncSyncFrom", promptEndpoint)},
		}
	},
	"MCORE_FS/1.5": func(o *dutOperator) []promptHandler {
		return []promptHandler{o.pairs("2", `^Using the DUT vendor's provided interface, commission the ICD device`)}
	},
	"ECOINFO/2.1": func(o *dutOperator) []promptHandler {
		return []promptHandler{{step: "0", match: regexp.MustCompile(`^Paused test to allow for manufacturer to satisfy precondition`), min: 1, max: 1, answer: o.pairsOwnDevice}}
	},
	"ECOINFO/2.2": func(o *dutOperator) []promptHandler {
		return []promptHandler{
			{step: "2a", match: regexp.MustCompile(`^Add a bridged device using method`), min: 1, max: 1, answer: o.pairsOwnDevice},
			{step: "3a", match: regexp.MustCompile(`^Removed bridged device added in step 2a`), min: 1, max: 1, answer: o.command("FabricSyncRemoveDevice", nil)},
		}
	},
}

// variantPICSCodes are the codes a variant's composition decides beside its
// slices.
var variantPICSCodes = map[string]map[string]string{
	// From the flag and not from the attribute TC-CCTRL-2.1 compares it with.
	variantFabricSync: {"MCORE.FS": "1"},
}

// runCasePrompts runs a case's script and carries out its prompts.
func runCasePrompts(ctx context.Context, o *dutOperator, prompts func(*dutOperator) []promptHandler, args []string) (string, error) {
	// The script's apps, and the one the operator starts, begin factory new.
	if err := clearAppState(ctx, o.h); err != nil {
		return "", err
	}
	run, exit, err := o.h.execPrompted(ctx, o.work, nil, prompts(o), args...)
	for _, a := range run.answered {
		o.t.Logf("step %s answered %q — %s", a.step, a.answer.line, a.answer.seen)
	}
	return run.output, errors.Join(err, exit)
}

const (
	// operatorPairing bounds a command that commissions a device; the daemon
	// ends it at 60 s (fabricSyncPair).
	operatorPairing = 70 * time.Second
	operatorResult  = 10 * time.Second
)

// approves answers a prompt that waits for the approval of a commissioning
// request: once the CommissioningRequestResult is out.
func (o *dutOperator) approves(times int) promptHandler {
	return promptHandler{
		step: "approve", match: regexp.MustCompile(`^Approve Commissioning approval request`), min: times, max: times,
		answer: func(ctx context.Context, _ string) (promptAnswer, error) {
			from := len(o.dut().snapshotStderr())
			if _, err := o.dut().apply(map[string]any{"Name": "FabricSyncApprove"}, operatorResult); err != nil {
				return promptAnswer{}, err
			}
			var result string
			if !waitFor(ctx, operatorResult, func() bool {
				result = reApprovalResult.FindString(o.dut().snapshotStderr()[from:])
				return result != ""
			}) {
				return promptAnswer{}, fmt.Errorf("the DUT reported no result of the approval within %v", operatorResult)
			}
			return enter(observed("the DUT's log", "%s", result))
		},
	}
}

var (
	reApprovalResult = regexp.MustCompile(`msg=matter\.commissioner_control\.approval_result request_id=\d+ status=0`)
	reBridged        = regexp.MustCompile(`msg=fabricsync\.bridged node_id=\d+ endpoint=\d+`)
	rePromptQR       = regexp.MustCompile(`(?m)^- setupQRCode: (MT:\S+)`)
	rePromptEndpoint = regexp.MustCompile(`(?m)^- endpointID: (\d+)`)
)

// promptCode takes the QR code out of a prompt. The manual code beside it has
// four bits of the discriminator, which the DUT's own window may share.
func promptCode(prompt string) (map[string]any, error) {
	m := rePromptQR.FindStringSubmatch(prompt)
	if m == nil {
		return nil, fmt.Errorf("the prompt names no QR code: %q", prompt)
	}
	return map[string]any{"SetupCode": m[1]}, nil
}

func promptEndpoint(prompt string) (map[string]any, error) {
	m := rePromptEndpoint.FindStringSubmatch(prompt)
	if m == nil {
		return nil, fmt.Errorf("the prompt names no endpoint: %q", prompt)
	}
	ep, err := strconv.ParseUint(m[1], 10, 16)
	return map[string]any{"EndpointId": ep}, err
}

// pairs answers a prompt that has the DUT commission the device it names.
func (o *dutOperator) pairs(step, match string) promptHandler {
	return promptHandler{step: step, match: regexp.MustCompile(match), min: 1, max: 1, answer: o.command("FabricSyncPairDevice", promptCode)}
}

// command carries out a prompt by one app-pipe command, with the fields the
// prompt gives, and answers with what the DUT logged of it.
func (o *dutOperator) command(name string, fields func(prompt string) (map[string]any, error)) func(context.Context, string) (promptAnswer, error) {
	return func(ctx context.Context, prompt string) (promptAnswer, error) {
		cmd := map[string]any{}
		if fields != nil {
			var err error
			if cmd, err = fields(prompt); err != nil {
				return promptAnswer{}, err
			}
		}
		return o.act(ctx, name, cmd)
	}
}

func (o *dutOperator) act(ctx context.Context, name string, cmd map[string]any) (promptAnswer, error) {
	cmd["Name"] = name
	from := len(o.dut().snapshotStderr())
	log, err := o.dut().apply(cmd, operatorPairing)
	if err != nil {
		return promptAnswer{}, err
	}
	seen := "applied " + name
	if m := reBridged.FindString(log); m != "" {
		seen += ": " + m
	} else if name == "FabricSyncPairDevice" || name == "FabricSyncSyncFrom" {
		return promptAnswer{}, fmt.Errorf("the DUT applied %s without bridging a node", name)
	}
	if name != "FabricSyncAddBridge" { // which changes no endpoint
		if !waitFor(ctx, operatorResult, func() bool { return topologyReported(o.dut().snapshotStderr(), from) }) {
			return promptAnswer{}, fmt.Errorf("the DUT did not report the changed endpoints to every subscription within %v of %s", operatorResult, name)
		}
	}
	return enter(observed("the DUT's log", "%s", seen))
}

var (
	reSubscribed   = regexp.MustCompile(`msg=matter\.rx\.im\.subscribe .*subscription_id=(\d+) `)
	reUnsubscribed = regexp.MustCompile(`msg=matter\.subscribe\.peer_rejected .*subscription_id=(\d+) `)
	reReported     = regexp.MustCompile(`msg=matter\.tx\.subscribe\.report .*subscription_id=(\d+) `)
)

// topologyReported tells from the daemon's log whether its endpoints changed
// at or after the offset from and every subscription open then has been sent a
// report since. The scripts check what they read against their own
// subscription (matter_testing.py:2605 at 043d5633), at once after an Enter: a
// value that differs is looked at again for three seconds (:2840, :2846), but an
// attribute never reported fails the case at once (:2828). A tester at the
// keyboard is never that fast.
func topologyReported(log string, from int) bool {
	at := strings.LastIndex(log[from:], "msg=matter.bridge.reassembled ")
	if at < 0 {
		return false
	}
	before, since := log[:from+at], log[from+at:]
	open := map[string]bool{}
	for _, m := range reSubscribed.FindAllStringSubmatch(before, -1) {
		open[m[1]] = true
	}
	for _, m := range reUnsubscribed.FindAllStringSubmatch(log, -1) {
		delete(open, m[1])
	}
	for _, m := range reReported.FindAllStringSubmatch(since, -1) {
		delete(open, m[1])
	}
	return len(open) == 0
}

// TestTopologyReported: a report before the change, or to one of two
// subscriptions, is not enough.
func TestTopologyReported(t *testing.T) {
	t.Parallel()
	const (
		changed = "level=INFO msg=matter.bridge.reassembled subsystem=matter.bridge bridged_endpoints=43\n"
		sub1    = "level=DEBUG msg=matter.rx.im.subscribe subsystem=matter.bridge subscription_id=1 paths=1\n"
		sub2    = "level=DEBUG msg=matter.rx.im.subscribe subsystem=matter.bridge subscription_id=2 paths=1\n"
		sent1   = "level=DEBUG msg=matter.tx.subscribe.report subsystem=matter.bridge subscription_id=1 paths=50\n"
		sent2   = "level=DEBUG msg=matter.tx.subscribe.report subsystem=matter.bridge subscription_id=2 paths=1\n"
		ended2  = "level=INFO msg=matter.subscribe.peer_rejected subsystem=matter.bridge subscription_id=2 exchange_id=4\n"
	)
	start := changed + sub1 + sub2
	for log, want := range map[string]bool{
		"":                              false,
		sent1 + sent2:                   false,
		sent1 + sent2 + changed:         false,
		changed + sent1:                 false,
		changed + sent1 + sent2:         true,
		sent2 + changed + sent2 + sent1: true,
		ended2 + changed + sent1:        true,
	} {
		if got := topologyReported(start+log, len(start)); got != want {
			t.Errorf("%v, want %v after:\n%s", got, want, log)
		}
	}
}

// The device the operator brings along where the script starts none: chip's
// all-devices-app, on the port the two ECOINFO scripts give the one they start
// in chip's CI (TC_ECOINFO_2_1.py:122, TC_ECOINFO_2_2.py:120 at 043d5633).
const (
	operatorDevicePort          = 5544
	operatorDeviceDiscriminator = 2741
	operatorDevicePasscode      = 20202021
)

// pairsOwnDevice starts a device and has the DUT commission it.
func (o *dutOperator) pairsOwnDevice(ctx context.Context, _ string) (promptAnswer, error) {
	app := harnessAppPaths["${ALL_DEVICES_APP}"]
	o.t.Cleanup(func() { _, _ = o.h.exec(context.Background(), "pkill", "-f", app+" ") })
	log := filepath.Join(o.work, "operator-device.log")
	if out, err := o.h.execIn(ctx, o.work, "sh", "-c", fmt.Sprintf("%s --KVS %s --secured-device-port %d --discriminator %d --passcode %d >%s 2>&1 &",
		app, filepath.Join(o.work, "operator-device-kvs"), operatorDevicePort, operatorDeviceDiscriminator, operatorDevicePasscode, log)); err != nil {
		return promptAnswer{}, fmt.Errorf("start %s: %w: %s", app, err, out)
	}
	// The line the scripts wait for as well (TC_ECOINFO_2_1.py:135).
	if !waitFor(ctx, 30*time.Second, func() bool {
		_, err := o.h.exec(ctx, "grep", "-q", "Server initialization complete", log)
		return err == nil
	}) {
		out, _ := o.h.exec(ctx, "tail", "-n", "40", log)
		return promptAnswer{}, fmt.Errorf("%s did not come up within 30s:\n%s", app, out)
	}
	code, err := setup.QRCode(setup.Payload{DiscoveryCaps: setup.DiscoveryOnIP, Discriminator: operatorDeviceDiscriminator, Passcode: operatorDevicePasscode})
	if err != nil {
		return promptAnswer{}, err
	}
	return o.act(ctx, "FabricSyncPairDevice", map[string]any{"SetupCode": code})
}
