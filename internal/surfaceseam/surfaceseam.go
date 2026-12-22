// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package surfaceseam carries the one-way seam through which the
// surface/surfacetest support package gives a surface.Policies value a
// controller profile the register (notes/parity/controller_profiles.md)
// does not list.
//
// Direction of the edge: package surface installs [WithProfiles] from its
// init; surfacetest reads it. The generated profile table is data that
// only the register's evidence changes; a test that needs a Reproduced
// remove rule runs it through this seam instead of a register row, and no
// exported field of surface.Policies exists only to serve tests.
package surfaceseam

// WithProfiles is func(surface.Policies, []surface.Profile)
// surface.Policies, in form V: held as any because surface imports this
// package to install it, its function type asserted once by surfacetest at
// its package initialisation. It returns the policies with the profiles
// known and selected. Set by surface's init; nil until that package is
// linked.
var WithProfiles any
