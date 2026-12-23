// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"testing"
)

// TestProgramClose holds Program's Close to its contract: the context is
// cancelled before the cleanups run, the cleanups run last-registered
// first, the temporary directories are removed after the cleanups
// registered after them, and a second Close does nothing.
func TestProgramClose(t *testing.T) {
	p := NewProgram("close")
	if p.Name() != "close" {
		t.Fatalf("Name %q", p.Name())
	}
	p.Helper()
	dir1, dir2 := p.TempDir(), p.TempDir()
	if dir1 == dir2 {
		t.Fatalf("TempDir returned %q twice", dir1)
	}
	var order []int
	p.Cleanup(func() {
		if _, err := os.Stat(dir1); err != nil {
			t.Errorf("TempDir removed before a cleanup registered after it: %v", err)
		}
		order = append(order, 1)
	})
	p.Cleanup(func() {
		if p.Context().Err() == nil {
			t.Error("context not cancelled before the cleanups")
		}
		order = append(order, 2)
	})
	p.Close()
	p.Close()
	if len(order) != 2 || order[0] != 2 || order[1] != 1 {
		t.Fatalf("cleanups ran %v, want [2 1]", order)
	}
	for _, d := range []string{dir1, dir2} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("TempDir %s not removed: %v", d, err)
		}
	}
	ran := false
	p.Cleanup(func() { ran = true })
	if !ran {
		t.Fatal("a Cleanup after Close did not run at once")
	}
}

// TestProgramFatal holds Fatal and Fatalf to closing the program and then
// panicking with the message.
func TestProgramFatal(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(p *Program)
	}{
		{"Fatal", func(p *Program) { p.Fatal("boom ", 1) }},
		{"Fatalf", func(p *Program) { p.Fatalf("boom %d", 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewProgram("fatal")
			cleaned := false
			p.Cleanup(func() { cleaned = true })
			var got any
			func() {
				defer func() { got = recover() }()
				tc.fail(p)
			}()
			if got != "boom 1" {
				t.Fatalf("panic %#v, want \"boom 1\"", got)
			}
			if !cleaned || p.Context().Err() == nil {
				t.Fatalf("cleaned %v, context %v: Fatal did not close the program", cleaned, p.Context().Err())
			}
		})
	}
}

// TestProgramLogf holds the log to SetOutput: discarded by default, one
// line per call, safe from several goroutines.
func TestProgramLogf(t *testing.T) {
	p := NewProgram("log")
	defer p.Close()
	p.Logf("dropped")
	var buf bytes.Buffer
	p.SetOutput(&buf)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { p.Logf("line %d", 1) })
	}
	wg.Wait()
	p.Logf("last\n")
	p.SetOutput(nil)
	p.Logf("dropped")
	if got := buf.String(); got != strings.Repeat("line 1\n", 4)+"last\n" {
		t.Fatalf("log %q", got)
	}
}

// TestSlotKey holds the loopback slot's owner keys: a test's is its name;
// a program's is its own, distinct between two programs of one name and
// outside every test's tree.
func TestSlotKey(t *testing.T) {
	if got := slotKey(t); got != t.Name() {
		t.Fatalf("slotKey(t) %q, want %q", got, t.Name())
	}
	a, b := NewProgram("same"), NewProgram("same")
	defer a.Close()
	defer b.Close()
	ka, kb := slotKey(a), slotKey(b)
	if ka == kb {
		t.Fatalf("two programs of one name share the key %q", ka)
	}
	if !strings.HasPrefix(ka, "\x00") || strings.HasPrefix(t.Name(), ka) {
		t.Fatalf("program key %q can meet a test's name", ka)
	}
}

// TestProgramHoldsLoopbackSlot holds a program to the slot's life cycle:
// it takes the slot under its own key and releases it at Close.
func TestProgramHoldsLoopbackSlot(t *testing.T) {
	p := NewProgram("slot")
	holdLoopbackSlot(p)
	loopbackSlot.mu.Lock()
	holder := loopbackSlot.holder
	loopbackSlot.mu.Unlock()
	p.Close()
	if holder != p.slot {
		t.Fatalf("holder %q, want %q", holder, p.slot)
	}
	loopbackSlot.mu.Lock()
	defer loopbackSlot.mu.Unlock()
	if loopbackSlot.holder == p.slot {
		t.Fatal("the slot outlived the program's Close")
	}
}
