// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build chiptool

package chiptool

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The family cases that ask an operator to act on the DUT, and the operator:
// the daemon's app pipe carries the act out, and the answer rests on what the
// daemon then shows (prompts_test.go).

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
	"MEDIAPLAYBACK/6.11": (*dutOperator).playsTwoContents,
	"MEDIAPLAYBACK/6.12": (*dutOperator).playsTwoContents,
}

// operatorResult bounds an act the daemon carries out at once.
const operatorResult = 10 * time.Second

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

// playsTwoContents answers the prompts of a case that has the operator start
// one content and then another: the daemon's "show" and "music"
// (examples/reference-bridge/media.go demoContents).
func (o *dutOperator) playsTwoContents() []promptHandler {
	return []promptHandler{o.playsContent("2", "first", "show"), o.playsContent("4", "second", "music")}
}

// playsContent answers a prompt that waits for a content to play: once the
// daemon's player says that it plays it.
func (o *dutOperator) playsContent(step, ordinal, content string) promptHandler {
	return promptHandler{
		step: step, match: regexp.MustCompile(`^Start playing the ` + ordinal + ` piece of content on the DUT`), min: 1, max: 1,
		answer: func(context.Context, string) (promptAnswer, error) {
			log, err := o.dut().apply(map[string]any{"Name": "MediaPlayContent", "Content": content}, operatorResult)
			if err != nil {
				return promptAnswer{}, err
			}
			started, err := contentStarted(log, content)
			if err != nil {
				return promptAnswer{}, err
			}
			return enter(observed("the DUT's log", "%s", started))
		},
	}
}

var reContentStarted = regexp.MustCompile(`msg=media\.content_started content=\S+ playing=true(?: .*)?`)

// contentStarted is the daemon's record that the content plays, out of what it
// logged of the command.
func contentStarted(log, content string) (string, error) {
	started := reContentStarted.FindString(log)
	if !strings.HasPrefix(started, "msg=media.content_started content="+content+" ") {
		return "", fmt.Errorf("the DUT does not say that it plays %q:\n%s", content, log)
	}
	return started, nil
}

// TestContentStarted: neither another content nor one that does not play is an
// observation.
func TestContentStarted(t *testing.T) {
	t.Parallel()
	const line = "msg=media.content_started content=show playing=true available_commands=\"[0 1]\" content_type=1"
	if got, err := contentStarted("level=INFO "+line+"\nlevel=DEBUG msg=other\n", "show"); err != nil || got != line {
		t.Errorf("%q, %v", got, err)
	}
	for _, log := range []string{
		"", "level=INFO " + line + "\n",
		"level=INFO msg=media.content_started content=music playing=false\n",
	} {
		if got, err := contentStarted(log, "music"); err == nil {
			t.Errorf("%q taken from %q", got, log)
		}
	}
}
