// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package versiondef resolves what the module keeps by Matter version (ADR
// 0039): the generated packages choose their definition with [Line], and a
// server takes what it is built from at the profile its configuration names
// ([Check], [Derive]), never from a package variable.
package versiondef

import (
	"errors"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/internal/versionseam"
	"thingfabric.dev/go-fabric/schema"
)

// ErrNoVersion is a configuration without its Version: the host's, or the
// module's own, wiring fault.
var ErrNoVersion = errors.New("no Matter version: Version is required")

// Line is the line by which the generated tables key what p's version
// holds. It panics without p: what a cluster is was asked for without a
// version, a wiring fault no default hides. what names the thing asked for.
func Line(p *schema.VersionProfile, what string) string {
	if p == nil {
		panic(fmt.Sprintf("versiondef: %s was asked for without a Matter version: a nil *schema.VersionProfile reached it, which a configuration without its Version hands on", what))
	}
	return versionseam.DefinitionLine(p.Line())
}

// Check is [ErrNoVersion] without p, the Version of the configuration that
// config names.
func Check(p *schema.VersionProfile, config string) error {
	if p == nil {
		return fmt.Errorf("%s: %w", config, ErrNoVersion)
	}
	return nil
}

// Derived is a value derived from a definition, once per definition: what a
// server without a selection of its own shares with the other servers of its
// Matter version.
type Derived[D, T any] struct {
	define func(*schema.VersionProfile) *D
	derive func(*D) (T, error)

	mu     sync.Mutex
	values map[*D]T
}

// Derive returns the values derive makes of what define holds. A value is
// shared, so it is read-only; derive is asked with nil for a version that
// has no definition, and an error is not kept.
func Derive[D, T any](define func(*schema.VersionProfile) *D, derive func(*D) (T, error)) *Derived[D, T] {
	return &Derived[D, T]{define: define, derive: derive, values: map[*D]T{}}
}

// At is the value of p's version. It panics without p, as [Line] does.
func (d *Derived[D, T]) At(p *schema.VersionProfile) (T, error) {
	def := d.define(p)
	d.mu.Lock()
	defer d.mu.Unlock()
	if v, ok := d.values[def]; ok {
		return v, nil
	}
	v, err := d.derive(def)
	if err == nil {
		d.values[def] = v
	}
	return v, err
}

// Any is the first served version's answer to ask, ascending: for a name in a
// text or a register, where no version is at hand. A name is the same in
// every version that has it, so which version answers does not show.
func Any[T any](ask func(p *schema.VersionProfile) (T, bool)) (T, bool) {
	for _, p := range schema.VersionProfiles() {
		if v, ok := ask(p); ok {
			return v, true
		}
	}
	var none T
	return none, false
}
