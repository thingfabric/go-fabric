// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"log"
	"os"
	"testing"
)

// tb is what bridgetest and fabrictest ask of a test, for a program: it logs and ends.
type tb struct {
	testing.TB
	cleanups []func()
}

func (*tb) Helper()                         {}
func (*tb) Name() string                    { return "fixture" }
func (*tb) Failed() bool                    { return false }
func (*tb) Context() context.Context        { return context.Background() }
func (*tb) TempDir() string                 { return must1(os.MkdirTemp(outPath(""), "tmp")) }
func (*tb) Log(args ...any)                 { log.Println(args...) }
func (*tb) Logf(format string, args ...any) { log.Printf(format, args...) }
func (*tb) Error(args ...any)               { log.Fatalln(args...) }
func (*tb) Errorf(f string, args ...any)    { log.Fatalf(f, args...) }
func (*tb) Fatal(args ...any)               { log.Fatalln(args...) }
func (*tb) Fatalf(f string, args ...any)    { log.Fatalf(f, args...) }
func (t *tb) Cleanup(f func())              { t.cleanups = append(t.cleanups, f) }
func (t *tb) close() {
	for i := len(t.cleanups) - 1; i >= 0; i-- {
		t.cleanups[i]()
	}
}
