// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package twotypes is a fixture: one type quiesces, the second, which
// arms its own timer, does not.
package twotypes

import (
	"context"
	"time"
)

// First quiesces.
type First struct{ t *time.Timer }

// Arm arms.
func (f *First) Arm() { f.t = time.AfterFunc(time.Second, func() {}) }

// MatterClose stops.
func (f *First) MatterClose(context.Context) error { f.t.Stop(); return nil }

// Second does not.
type Second struct{ t *time.Timer }

// Arm arms.
func (s *Second) Arm() { s.t = time.AfterFunc(time.Second, func() {}) }
