// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package versiondef_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestLine: a served version has its own line, a test's preview the one of
// the definitions it uses, and no version is a panic that names the wiring.
func TestLine(t *testing.T) {
	t.Parallel()
	for _, p := range append(schema.VersionProfiles(), versiontest.Profile()) {
		if got := versiondef.Line(p, "x"); got != p.Line() {
			t.Errorf("the line of %s is %q", p.Line(), got)
		}
	}
	served := schema.VersionProfiles()
	if got, want := versiondef.Line(versiontest.Preview(), "x"), served[len(served)-1].Line(); got != want {
		t.Errorf("the preview uses the definitions of %q, want %q", got, want)
	}
	defer func() {
		msg, _ := recover().(string)
		for _, want := range []string{"the lamp", "without a Matter version", "configuration without its Version"} {
			if !strings.Contains(msg, want) {
				t.Errorf("the panic %q does not say %q", msg, want)
			}
		}
	}()
	versiondef.Line(nil, "the lamp")
}

func TestCheck(t *testing.T) {
	t.Parallel()
	if err := versiondef.Check(versiontest.Profile(), "x.Config"); err != nil {
		t.Errorf("with a version: %v", err)
	}
	if err := versiondef.Check(nil, "x.Config"); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), "x.Config") {
		t.Errorf("without one: %v", err)
	}
}

// TestDerive: a value is made once a definition, not once a version, and an
// error is tried again.
func TestDerive(t *testing.T) {
	t.Parallel()
	one, two := "one", "two"
	current, preview := versiontest.Profile(), versiontest.Preview()
	calls := 0
	shared := versiondef.Derive(func(*schema.VersionProfile) *string { return &one }, func(d *string) (string, error) {
		calls++
		return *d + "!", nil
	})
	for _, p := range []*schema.VersionProfile{current, preview, current} {
		if got, err := shared.At(p); err != nil || got != "one!" {
			t.Errorf("at %s: %q, %v", p.Line(), got, err)
		}
	}
	if calls != 1 {
		t.Errorf("derived %d times of one definition", calls)
	}
	refused := errors.New("refused")
	calls = 0
	own := versiondef.Derive(func(p *schema.VersionProfile) *string {
		if p == preview {
			return &two
		}
		return nil
	}, func(d *string) (string, error) {
		calls++
		if d == nil {
			return "", refused
		}
		return *d, nil
	})
	if got, err := own.At(preview); err != nil || got != "two" {
		t.Errorf("the version's own: %q, %v", got, err)
	}
	for range 2 {
		if _, err := own.At(current); !errors.Is(err, refused) {
			t.Errorf("a version without a definition: %v", err)
		}
	}
	if calls != 3 {
		t.Errorf("derived %d times, want an error tried again", calls)
	}
}

func TestAny(t *testing.T) {
	t.Parallel()
	asked := 0
	name, ok := versiondef.Any(func(p *schema.VersionProfile) (string, bool) { asked++; return p.ClusterName(0x0006) })
	if !ok || name != "OnOff" || asked != 1 {
		t.Errorf("Any = %q, %v after %d versions, want the first version's OnOff", name, ok, asked)
	}
	if name, ok := versiondef.Any(func(p *schema.VersionProfile) (string, bool) { return p.ClusterName(0xFFF1_FC00) }); ok {
		t.Errorf("Any = %q for a cluster no version has", name)
	}
}
