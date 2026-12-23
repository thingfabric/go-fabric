// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fixture is the slogcheck guard's negative case.
package fixture

import (
	"cmp"
	"log/slog"
)

var packageLogger = slog.Default() // flagged: (package)

type component struct{ log *slog.Logger }

// newComponent takes the nil default: passes.
func newComponent(l *slog.Logger) *component {
	if l == nil {
		l = slog.Default()
	}
	return &component{log: cmp.Or(l, slog.Default())}
}

// logger is an accessor: passes.
func (c *component) logger() *slog.Logger {
	if c.log != nil {
		return c.log
	}
	return slog.Default()
}

// direct logs past the component: flagged twice.
func (c *component) direct() {
	slog.Default().Info("fixture.direct")
	go func() { slog.Default().Info("fixture.literal") }()
}

// wrongTarget assigns the default to another variable than it tested:
// flagged.
func wrongTarget(a, b *slog.Logger) *slog.Logger {
	if a == nil {
		b = slog.Default()
	}
	return b
}
