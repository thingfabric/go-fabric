// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	gocontroller "thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/controller/dcl"
	"thingfabric.dev/go-fabric/secure/setup"
)

// The cases matter.js runs through chip's own Python script with its
// controller as the DUT (prompt-driven-python-test.ts:47 at effbe2151): the script starts its device
// (TH_SERVER) in the harness container, prompts for what the DUT is to do and
// judges the result. Here the DUT is the Go controller in this process; the
// prompts are answered by the rules of prompts_test.go. They belong to the
// Go-TH leg because the DUT is the controller: the family run's DUT is the
// daemon, for which MCORE.ROLE.COMMISSIONER is 0.
//
// A script prompts only with PICS_SDK_CI_ONLY at 0; at 1 it acts as its own
// counterpart and no DUT is asked anything.

func init() {
	registerGoCert(caseSC35)
	registerGoCert(caseDA19)
}

// promptScript is one of chip's scripts with the answers to its prompts.
type promptScript struct {
	// file is the script below /src/python_testing, test its method.
	file, test string
	// args are its arguments; the apps are named as chip's CI names them.
	args []string
	// app is the binary the script starts as its device, ended with it.
	app      string
	handlers []promptHandler
	timeout  time.Duration
	// output, when set, takes every line of the script and of the app it
	// starts as it is printed, also while a handler waits.
	output io.Writer
}

// lineRecord is a record of the lines written to it.
type lineRecord struct {
	record[string]
	open strings.Builder
}

func (r *lineRecord) Write(p []byte) (int, error) {
	r.open.Write(p)
	lines := strings.Split(r.open.String(), "\n")
	for _, l := range lines[:len(lines)-1] {
		r.add(stripANSI(l))
	}
	r.open.Reset()
	r.open.WriteString(lines[len(lines)-1])
	return len(p), nil
}

// runPrompted runs a script to its verdict. The case passes when the script
// passes and every prompt was answered from an observation.
func (th *goTH) runPrompted(s promptScript) error {
	h, err := startHarness()
	if err != nil {
		return fmt.Errorf("the harness container: %w", err)
	}
	// The script starts apps itself.
	if err := clearAppState(th.ctx, h); err != nil {
		return err
	}
	base, err := h.exec(th.ctx, "cat", "/src/app/tests/suites/certification/ci-pics-values")
	if err != nil {
		return fmt.Errorf("read ci-pics-values: %w", err)
	}
	work := newCaseWork(th.t, h)
	pics := writeComposedPICS(th.t, h, path.Base(work)+"-pics.txt", base, map[string]string{"PICS_SDK_CI_ONLY": "0"})
	argv := append([]string{
		"python3", "/src/python_testing/" + s.file, "--tests", s.test, "--PICS", pics,
		"--paa-trust-store-path", chipPAATrustStore, "--storage-path", filepath.Join(work, "admin_storage.json"),
		"--logs-path", filepath.Join(work, "logs"), "--timeout", strconv.Itoa(int(s.timeout.Seconds())),
	}, expandAppPaths(th.ctx, th.t, h, th.c.tc, s.args)...)

	// The script has its own time limit; this one is for a script that
	// outlives it.
	ctx, cancel := context.WithTimeout(th.ctx, s.timeout+time.Minute)
	defer cancel()
	// Whatever ends the run, nothing of the script stays in the container:
	// killing `docker exec` does not reach it.
	defer func() {
		_, _ = h.exec(context.Background(), "pkill", "-f", s.file)
		_, _ = h.exec(context.Background(), "pkill", "-f", s.app+" ")
	}()
	run, exit, err := h.execPrompted(ctx, work, s.output, s.handlers, argv...)
	log := saveCaseLog(goCertID(th.c.tc), run.output)
	counts, pass := parsePython(run.output)
	if err != nil {
		// A script that failed on its own asks nothing more: its verdict is
		// the cause then.
		return fmt.Errorf("%w\nthe script's output: %s\n%s", err, log, verdictLines(run.output))
	}
	if exit != nil {
		return fmt.Errorf("the script did not pass: %w: %+v\nfull output: %s\n%s", exit, counts, log, verdictLines(run.output))
	}
	if !pass {
		return fmt.Errorf("the script did not pass: %+v\nfull output: %s\n%s", counts, log, verdictLines(run.output))
	}
	if len(run.answered) == 0 {
		return fmt.Errorf("the script passed without a prompt, so nothing was put to the DUT; full output: %s", log)
	}
	th.script = &scriptCounts{caseCounts: counts, prompts: len(run.answered)}
	for _, a := range run.answered {
		th.note("step %s answered %q — %s", a.step, a.answer.line, a.answer.seen)
	}
	return nil
}

// execPrompted runs a script in the container from dir and answers its prompts;
// output, when not nil, takes its lines as they are printed. exit is how the
// script ended, err what kept a prompt from an answer.
func (h *harness) execPrompted(ctx context.Context, dir string, output io.Writer, handlers []promptHandler, argv ...string) (run promptRun, exit, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Unbuffered: a prompt that waits in the script's buffer is never seen.
	cmd := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", "-e", "PYTHONUNBUFFERED=1", "-w", dir, h.container}, argv...)...) //nolint:gosec // argv is the suite's own
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return run, nil, err
	}
	out, in := io.Pipe()
	cmd.Stdout, cmd.Stderr = in, in
	if err := cmd.Start(); err != nil {
		return run, nil, fmt.Errorf("start %v: %w", argv, err)
	}
	exited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = in.Close()
		exited <- err
	}()
	var read io.Reader = out
	if output != nil {
		read = io.TeeReader(out, output)
	}
	if run, err = drivePrompts(ctx, read, stdin, handlers); err != nil {
		cancel()
	}
	return run, <-exited, err
}

// --- the DUT's commissioning ---------------------------------------------------

// attestationRecord is the host of the DUT for a device's attestation: it
// goes on where no finding is an error and keeps the findings, which say why a
// device was refused.
type attestationRecord struct {
	mu       sync.Mutex
	findings []attestation.Finding
}

func (r *attestationRecord) policy() attestation.Policy {
	return attestation.Policy{Decide: func(_ context.Context, findings []attestation.Finding) (bool, string, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.findings = append(r.findings, findings...)
		return r.errorsLocked() == nil, "", nil
	}}
}

// all are the findings of every level.
func (r *attestationRecord) all() []attestation.Finding {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]attestation.Finding(nil), r.findings...)
}

// errors are the findings that refuse the device.
func (r *attestationRecord) errors() []attestation.Finding {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.errorsLocked()
}

func (r *attestationRecord) errorsLocked() []attestation.Finding {
	var out []attestation.Finding
	for _, f := range r.findings {
		if f.Level == attestation.LevelError {
			out = append(out, f)
		}
	}
	return out
}

// commissionAnswer commissions the device a code names and answers "Y" for a
// commissioned node, "N" for a device refused by its attestation. Every other
// end — no device, a time limit, a failed handshake — is no answer.
func commissionAnswer(ctx context.Context, c *gocontroller.Controller, code string, limit time.Duration) (*client.Node, promptAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var rec attestationRecord
	n, err := c.Pair(ctx, code, gocontroller.PairOptions{OnAttestationFailure: rec.policy()})
	switch {
	case err == nil:
		addr, _ := n.PeerAddress()
		a, err := yes(observed("the DUT's Pair", "commissioned node 0x%X, no attestation finding of level error", addr.NodeID))
		return n, a, err
	case errors.Is(err, commissioner.ErrAttestationRejected) && len(rec.errors()) > 0:
		a, err := no(observed("the DUT's Pair", "refused by attestation: %v (%v)", rec.errors(), err))
		return nil, a, err
	default:
		return nil, promptAnswer{}, fmt.Errorf("the DUT neither commissioned the device nor refused its attestation: %w", err)
	}
}

// --- TC-SC-3.5 -------------------------------------------------------------------

const (
	// sc35Discriminator is TH_SERVER's in every window (TC_SC_3_5.py:67 at
	// 043d5633); the passcode is new per window and only in the prompt.
	sc35Discriminator = 1234
	// sc35Prompts: one for each commissioning, of which 4c depends on an ICAC in
	// the chain the DUT issues (matter.js MINIMUM_PROMPTS,
	// TC-SC-3.5.test.ts:36-37 at effbe2151). Ours has one, so that the DUT also
	// meets the Sigma2 with the corrupt ICAC.
	sc35Prompts = 5
	// sc35Search ends the search for a TH_SERVER that is not there before the
	// script stops waiting at 90 s (ATTEMPT_DISCOVERY_TIMEOUT,
	// TC-SC-3.5.test.ts:34).
	sc35Search = 30 * time.Second
)

var (
	reSC35Prompt   = regexp.MustCompile(`^Please commission the TH_SERVER app from DUT using the Manual Pairing Code below:`)
	reSC35Passcode = regexp.MustCompile(`Manual Pairing Code: \d+\s+\(chip-tool: pairing onnetwork \d+ (\d+)\)`)
)

// caseSC35 mirrors TC-SC-3.5: TH_SERVER corrupts a part of its Sigma2 per
// step and the script reads on TH_SERVER's side that the DUT refused the
// handshake with INVALID_PARAMETER and that the window is still open. Each
// attempt runs on a controller of its own, closed before the next, so that no
// earlier one retries into a later step (tc-sc-3.5-support.ts
// CommissioningAttempts at effbe2151).
func caseSC35() goCertCase {
	r := &sc35Run{}
	return goCertCase{
		tc: "TC-SC-3.5", line: 160, role: roleDUT, noDaemon: true, image: true, finalize: func(*goTH) { r.retire() },
		steps: []goStep{{n: "run", line: 198, title: "TC_SC_3_5.py with the DUT commissioning TH_SERVER at each prompt", run: r.run}},
	}
}

type sc35Run struct {
	attempts int
	ctrl     *gocontroller.Controller
	cancel   context.CancelFunc
	done     chan struct{}
}

func (r *sc35Run) run(th *goTH) error {
	return th.runPrompted(promptScript{
		file: "TC_SC_3_5.py", test: "test_TC_SC_3_5", args: []string{"--string-arg", "th_server_app_path:${ALL_CLUSTERS_APP}"},
		app: "chip-all-clusters-app", timeout: 10 * time.Minute,
		handlers: []promptHandler{{
			step: "commission", match: reSC35Prompt, min: sc35Prompts, max: sc35Prompts,
			answer: func(_ context.Context, prompt string) (promptAnswer, error) { return r.attempt(th, prompt) },
		}},
	})
}

// attempt starts a commissioning on a fresh DUT and answers once the DUT has
// found TH_SERVER and opened PASE with it: "Input anything once commissioning
// has started". The script judges how it ends.
func (r *sc35Run) attempt(th *goTH, prompt string) (promptAnswer, error) {
	r.retire()
	m := reSC35Passcode.FindStringSubmatch(prompt)
	if m == nil {
		return promptAnswer{}, fmt.Errorf("the prompt names no passcode: %q", prompt)
	}
	passcode, err := strconv.ParseUint(m[1], 10, 32)
	if err != nil {
		return promptAnswer{}, err
	}
	code, err := setup.ManualCode(sc35Discriminator, uint32(passcode))
	if err != nil {
		return promptAnswer{}, err
	}
	r.attempts++
	n := r.attempts
	ctrl, err := th.controllerWith(fmt.Sprintf("dut-%d", n), func(cfg *gocontroller.Config) { cfg.IntermediateCA = true })
	if err != nil {
		return promptAnswer{}, err
	}
	ctx, cancel := context.WithCancel(th.ctx)
	done := make(chan struct{})
	r.ctrl, r.cancel, r.done = ctrl, cancel, done
	started := make(chan string, 1)
	ended := make(chan error, 1)
	go func() {
		defer close(done)
		_, err := ctrl.Pair(ctx, code, gocontroller.PairOptions{
			AutoSubscribe: client.AutoSubscribeOff, SearchTimeout: sc35Search, OnAttestationFailure: attestation.Policy{On: attestation.Accept},
			Progress: func(_ context.Context, s gocontroller.PairingStep) {
				if s.Name == commissioner.StepPASE && s.Phase == gocontroller.PairingStarted {
					select {
					case started <- fmt.Sprintf("attempt %d: step %q started", n, s.Name):
					default:
					}
				}
			},
		})
		ended <- err
	}()
	select {
	case s := <-started:
		return enter(observed("the DUT's pairing progress", "%s", s))
	case err := <-ended:
		return promptAnswer{}, fmt.Errorf("attempt %d ended before PASE: %w", n, err)
	case <-ctx.Done():
		return promptAnswer{}, ctx.Err()
	}
}

// retire ends the current attempt: its controller closed, its commissioning
// ended.
func (r *sc35Run) retire() {
	if r.ctrl == nil {
		return
	}
	r.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = r.ctrl.Close(ctx)
	select {
	case <-r.done:
	case <-ctx.Done():
	}
	r.ctrl = nil
}

// --- TC-DA-1.9 -------------------------------------------------------------------

const (
	// da19Vectors are the script's vectors (TC_DA_1_9.py:129-186 at
	// 043d5633): six revoked ones, then one that is not, which shows that the
	// others were refused for their revocation.
	da19Vectors = 7
	// da19CommissionTimeout bounds one vector (COMMISSION_TIMEOUT,
	// TC-DA-1.9.test.ts:80 at effbe2151).
	da19CommissionTimeout = time.Minute
	revokedCertificates   = "/credentials/test/revoked-attestation-certificates"
)

var (
	reDA19Prompt = regexp.MustCompile(`^Please commission the DUT with:`)
	reDA19Code   = regexp.MustCompile(`Manual Pairing Code: '(\d+)'`)
	reDA19Set    = regexp.MustCompile(`Revocation Set: (\S+)`)
)

// caseDA19 mirrors TC-DA-1.9: the DUT is given the revocation set the prompt
// names and refuses the six vectors it revokes, as revoked, and commissions
// the seventh. matter.js answers "N" for a vector that timed out as well and
// fails the case itself afterwards (TC-DA-1.9.test.ts:196-203, :337-342); here
// a time limit is no answer at all.
func caseDA19() goCertCase {
	r := &da19Run{}
	return goCertCase{
		tc: "TC-DA-1.9", line: 271, role: roleDUT, noDaemon: true, image: true,
		steps: []goStep{{n: "run", line: 312, title: "TC_DA_1_9.py with the DUT commissioning the device of each vector", run: r.run}},
	}
}

type da19Run struct {
	store *dcl.CertificateStore
	ctrl  *gocontroller.Controller
	seen  int
}

func (r *da19Run) run(th *goTH) error {
	store, err := dcl.OpenCertificateStore(th.ctx, dcl.CertificateOptions{Logger: th.log})
	if err != nil {
		return err
	}
	defer store.Close()
	r.store = store
	if r.ctrl, err = th.controllerWith("dut", func(c *gocontroller.Config) {
		c.Attestation = attestation.Layered{attestation.TestStore(), store}
	}); err != nil {
		return err
	}
	return th.runPrompted(promptScript{
		file: "TC_DA_1_9.py", test: "test_TC_DA_1_9", app: "chip-all-clusters-app", timeout: 10 * time.Minute,
		args: []string{
			"--string-arg", "app_path:${ALL_CLUSTERS_APP}",
			"--string-arg", "dac_provider_base_path:" + revokedCertificates + "/dac-provider-test-vectors",
			"--string-arg", "revocation_set_base_path:" + revokedCertificates + "/revocation-sets",
		},
		handlers: []promptHandler{{
			step: "vector", match: reDA19Prompt, min: da19Vectors, max: da19Vectors,
			answer: func(ctx context.Context, prompt string) (promptAnswer, error) { return r.vector(ctx, th, prompt) },
		}},
	})
}

func (r *da19Run) vector(ctx context.Context, th *goTH, prompt string) (promptAnswer, error) {
	r.seen++
	code, set := reDA19Code.FindStringSubmatch(prompt), reDA19Set.FindStringSubmatch(prompt)
	if code == nil || set == nil {
		return promptAnswer{}, fmt.Errorf("the prompt names no pairing code or no revocation set: %q", prompt)
	}
	h, err := startHarness()
	if err != nil {
		return promptAnswer{}, err
	}
	data, err := h.exec(ctx, "cat", set[1])
	if err != nil {
		return promptAnswer{}, fmt.Errorf("read the revocation set: %w", err)
	}
	entries, err := dcl.ParseRevocationSet([]byte(data))
	if err != nil {
		return promptAnswer{}, err
	}
	if len(entries) == 0 {
		return promptAnswer{}, fmt.Errorf("the revocation set %s revokes nothing", set[1])
	}
	if err := r.store.InstallRevocations(entries); err != nil {
		return promptAnswer{}, err
	}
	n, a, err := commissionAnswer(ctx, r.ctrl, code[1], da19CommissionTimeout)
	if err != nil {
		return promptAnswer{}, fmt.Errorf("vector %d: %w", r.seen, err)
	}
	if n == nil {
		// The script takes any refusal; only one for the revocation answers
		// what it asks.
		if !strings.Contains(a.seen.text, string(attestation.CertificateRevoked)) {
			return promptAnswer{}, fmt.Errorf("vector %d was refused, but not as %s: %s", r.seen, attestation.CertificateRevoked, a.seen)
		}
		return a, nil
	}
	// The script ends the app after each vector; the DUT must not keep the
	// node, or it reconnects to the next one.
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := r.ctrl.Registry().Decommission(dctx, n); err != nil {
		return promptAnswer{}, fmt.Errorf("vector %d: the DUT could not drop the node: %w", r.seen, err)
	}
	return a, nil
}
