// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// loggingTB records what the site logs.
type loggingTB struct {
	*testing.T
	mu     sync.Mutex
	logs   []string
	logged chan struct{}
}

func (l *loggingTB) Logf(format string, args ...any) {
	l.mu.Lock()
	l.logs = append(l.logs, fmt.Sprintf(format, args...))
	l.mu.Unlock()
	select {
	case l.logged <- struct{}{}:
	default:
	}
	l.T.Logf(format, args...)
}

func (l *loggingTB) has(part string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.logs {
		if strings.Contains(s, part) {
			return true
		}
	}
	return false
}

// TestTeardownErrorsAreReported (R2-P6-test-2519 a): an error of what the
// site closes reaches the test's log instead of being dropped. The serve
// of a controller's socket that ends before the controller stopped it
// (b) is the controller's own report since the harness builds through
// controller.New (controller TestServeExitIsLogged).
func TestTeardownErrorsAreReported(t *testing.T) {
	t.Parallel()
	tb := &loggingTB{T: t, logged: make(chan struct{}, 1)}
	s := NewSite(tb, Options{})
	s.logTeardown("probe", errors.New("refused"))
	if !tb.has("probe: refused") {
		t.Error("a teardown error was not logged")
	}
}
