// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/fabrictest"
)

// lockedBuffer is a bytes.Buffer a logger's handler writes to from several
// goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestCommissioningCompleteOverCASEClosesThePASESession drives the whole
// commissioning — PASE, AddNOC over it (the PASE session adopted onto the
// new fabric), CommissioningComplete over CASE — on a node with the
// facade, as the reference daemon runs it, and requires what TC-DD-3.5
// steps 14 and 15 read, in their order (internal/chiptool,
// gocert_commissioning_test.go caseDD35: step 15 reads on from the line
// step 14 found): the successful CommissioningComplete's
// matter.gencomm.cmd_ok, then matter.session.pase_close with
// reason=commissioning_complete naming the PASE session the device
// cleared. Chip-tool run 47657946577 on 39c399502 found no such line after
// step 14's: the close ran inside the handler and logged before cmd_ok.
func TestCommissioningCompleteOverCASEClosesThePASESession(t *testing.T) {
	t.Parallel()
	holdSite(t)
	var logs lockedBuffer
	site := fabrictest.NewSite(t, fabrictest.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	u := site.UncommissionedPair(fabrictest.PairOptions{})
	p, err := u.Controller.Commission(parityCtx(t), u.Device, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatalf("commission: %v", err)
	}
	if !p.Commissioned() {
		t.Fatal("not commissioned")
	}
	out := logs.String()
	complete := strings.Index(out, "msg=matter.gencomm.cmd_ok command_name=CommissioningComplete")
	if complete < 0 {
		t.Fatal("no matter.gencomm.cmd_ok line for CommissioningComplete")
	}
	var closed string
	for line := range strings.SplitSeq(out[complete:], "\n") {
		if strings.Contains(line, "msg=matter.session.pase_close ") && strings.Contains(line, " reason=commissioning_complete ") {
			closed = line
			break
		}
	}
	if closed == "" {
		t.Fatalf("no matter.session.pase_close reason=commissioning_complete line after CommissioningComplete's cmd_ok (before it: %v)",
			strings.Contains(out[:complete], "reason=commissioning_complete"))
	}
	if !strings.Contains(closed, " ids=") || strings.HasSuffix(closed, " ids=") {
		t.Fatalf("the close named no PASE session: %s", closed)
	}
}
