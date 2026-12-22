// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valve

import (
	"log/slog"
	"testing"
)

// TestLoggerIsTheConfigured: the server logs on Config.Logger, and on the
// process default without one (ADR 0026 principle 9).
func TestLoggerIsTheConfigured(t *testing.T) {
	t.Parallel()
	l := slog.New(slog.DiscardHandler)
	if got := (&Server{log: l}).logger(); got != l {
		t.Errorf("logger() = %p, want the configured %p", got, l)
	}
	if got := (&Server{}).logger(); got != slog.Default() {
		t.Errorf("logger() without one = %p, want slog.Default()", got)
	}
}
