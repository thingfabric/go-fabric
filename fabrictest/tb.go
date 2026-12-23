// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// TB is what the package needs of its caller: the methods of
// [testing.TB] that [NewSite], [FailNodeLoad] and the hosts of a site
// call, and nothing more. A test passes its *testing.T or *testing.B; a
// program or an Example that has no test passes a [Program].
//
// Name identifies the caller as [testing.T.Name] does: a subtest's name
// extends its parent's with "/". A loopback site on a fake clock
// ([Options].Loopback) runs alone among the process's loopback sites,
// and the sites of one name and of the names that extend it count as
// one caller's; a TB of its own should therefore name its caller
// uniquely. A [Program] does not depend on its name for this.
type TB interface {
	Cleanup(func())
	Context() context.Context
	Fatal(args ...any)
	Fatalf(format string, args ...any)
	Helper()
	Logf(format string, args ...any)
	Name() string
	TempDir() string
}

// A test's testing.TB is a TB, and so is a Program.
var (
	_ TB = testing.TB(nil)
	_ TB = (*Program)(nil)
)

// Program is a [TB] for code that runs outside a test: a program, a
// command, an Example. It holds what a test would hold for a site —
// temporary directories, cleanups, a log and a context — until
// [Program.Close], which the program defers:
//
//	p := fabrictest.NewProgram("demo")
//	defer p.Close()
//	site := fabrictest.NewSite(p, fabrictest.Options{})
//
// A program has no test to fail. [Program.Fatal] and [Program.Fatalf]
// therefore close the program — its context is cancelled and its
// cleanups run, closing every site built on it — and then panic with the
// message; a deferred Close after that does nothing. A Program is safe
// for concurrent use.
type Program struct {
	name string
	// slot is the program's owner key in the loopback slot
	// (loopback_slot.go): unique per Program, and never a test's name
	// nor a prefix of one, so two programs of the same name do not share
	// the slot and no test runs inside a program's.
	slot string

	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	out      io.Writer
	cleanups []func()
	tempRoot string
	tempSeq  int
	closed   bool
}

// programSeq numbers the process's programs for their slot keys.
var programSeq atomic.Uint64

// NewProgram returns a Program named name. Its log goes nowhere until
// [Program.SetOutput] names a writer, so an Example's output holds only
// what the Example prints.
func NewProgram(name string) *Program {
	ctx, cancel := context.WithCancel(context.Background())
	return &Program{
		name:   name,
		slot:   "\x00program " + strconv.FormatUint(programSeq.Add(1), 10) + " (" + name + ")",
		ctx:    ctx,
		cancel: cancel,
		out:    io.Discard,
	}
}

// SetOutput sends the program's log ([Program.Logf]) to w; nil discards
// it again.
func (p *Program) SetOutput(w io.Writer) {
	if w == nil {
		w = io.Discard
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.out = w
}

// Name is the name the program was built with.
func (p *Program) Name() string { return p.name }

// Helper does nothing: a program reports no caller lines.
func (p *Program) Helper() {}

// Context is cancelled when the program closes, before its cleanups run,
// as a test's context is cancelled before its cleanups.
func (p *Program) Context() context.Context { return p.ctx }

// Logf writes one line to the program's output ([Program.SetOutput]).
func (p *Program) Logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if !strings.HasSuffix(msg, "\n") {
		msg += "\n"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = io.WriteString(p.out, msg)
}

// Cleanup registers fn to run when the program closes, the last
// registered first. A Cleanup during or after Close runs fn at once.
func (p *Program) Cleanup(fn func()) {
	p.mu.Lock()
	if !p.closed {
		p.cleanups = append(p.cleanups, fn)
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	fn()
}

// TempDir returns a new directory, removed when the program closes. Like
// a test's TempDir, each call returns a directory of its own; one that
// cannot be created is fatal ([Program.Fatalf]).
func (p *Program) TempDir() string {
	p.mu.Lock()
	root := p.tempRoot
	if root == "" {
		var err error
		root, err = os.MkdirTemp("", "fabrictest-")
		if err != nil {
			p.mu.Unlock()
			p.Fatalf("fabrictest: %s: TempDir: %v", p.name, err)
		}
		p.tempRoot = root
		// Registered at the first call, before the site that uses the
		// directory registers its own Close, so the directory is removed
		// after the site has closed (cleanups run last-registered first).
		p.cleanups = append(p.cleanups, func() { _ = os.RemoveAll(root) })
	}
	p.tempSeq++
	seq := p.tempSeq
	p.mu.Unlock()
	dir := filepath.Join(root, strconv.Itoa(seq))
	if err := os.Mkdir(dir, 0o700); err != nil {
		p.Fatalf("fabrictest: %s: TempDir: %v", p.name, err)
	}
	return dir
}

// Fatal is [Program.Fatalf] with the operands formatted as by fmt.Sprint.
func (p *Program) Fatal(args ...any) { p.fail(fmt.Sprint(args...)) }

// Fatalf closes the program — its context is cancelled and its cleanups
// run — and panics with the formatted message. A program has no test to
// fail and no goroutine to stop, so a panic is how its caller learns of
// it; a recover sees a string.
func (p *Program) Fatalf(format string, args ...any) { p.fail(fmt.Sprintf(format, args...)) }

func (p *Program) fail(msg string) {
	p.Close()
	panic(msg)
}

// Close cancels the program's context, then runs its cleanups, the last
// registered first, which closes every site built on the program and
// removes its temporary directories. A second Close, and a Close from
// inside a cleanup, does nothing.
func (p *Program) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()
	p.cancel()
	for {
		p.mu.Lock()
		n := len(p.cleanups)
		if n == 0 {
			p.mu.Unlock()
			return
		}
		fn := p.cleanups[n-1]
		p.cleanups = p.cleanups[:n-1]
		p.mu.Unlock()
		fn()
	}
}
