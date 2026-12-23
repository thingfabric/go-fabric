// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package wrapper is a fixture: cluster servers that wrap another one.
package wrapper

import "context"

// Inner is a server with a lifecycle.
type Inner struct{}

// MatterDescribe makes Inner a cluster server.
func (*Inner) MatterDescribe() {}

// MatterClose ends its work.
func (*Inner) MatterClose(context.Context) error { return nil }

// Hiding holds Inner by a named field and has no MatterClose: a type
// assertion on Hiding does not find Inner's lifecycle.
type Hiding struct{ inner *Inner }

// MatterDescribe makes Hiding a cluster server.
func (h *Hiding) MatterDescribe() { h.inner.MatterDescribe() }

// Forwarding holds Inner by a named field and forwards its lifecycle.
type Forwarding struct{ inner *Inner }

// MatterDescribe makes Forwarding a cluster server.
func (f *Forwarding) MatterDescribe() { f.inner.MatterDescribe() }

// MatterClose forwards.
func (f *Forwarding) MatterClose(ctx context.Context) error { return f.inner.MatterClose(ctx) }

// Embedding embeds Inner: the lifecycle is promoted.
type Embedding struct{ *Inner }
