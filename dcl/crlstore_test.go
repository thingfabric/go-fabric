// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestCRLStores holds both stores to the contract of [CRLStore].
func TestCRLStores(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]CRLStore{
		"memory":    &MemoryCRLStore{},
		"directory": DirectoryCRLStore{Path: filepath.Join(t.TempDir(), "not", "there", "yet")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			get := func(ns CRLNamespace, key string) []byte {
				t.Helper()
				b, err := s.Get(ctx, ns, key)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			keys := func(ns CRLNamespace) []string {
				t.Helper()
				k, err := s.Keys(ctx, ns)
				if err != nil {
					t.Fatal(err)
				}
				slices.Sort(k)
				return k
			}
			set := func(ns CRLNamespace, key string, value []byte) {
				t.Helper()
				if err := s.Set(ctx, ns, key, value); err != nil {
					t.Fatal(err)
				}
			}
			if get(CRLRecords, "AB") != nil || len(keys(CRLRecords)) != 0 {
				t.Fatal("an empty store holds something")
			}
			if err := s.Delete(ctx, CRLRecords, "AB"); err != nil {
				t.Fatalf("Delete of no value: %v", err)
			}
			value := []byte("first")
			set(CRLRecords, "AB", value)
			value[0] = 'X'
			set(CRLRecords, "CD", []byte("other"))
			set(CRLLookupRecords, "AB", []byte("1"))
			if got := get(CRLRecords, "AB"); !bytes.Equal(got, []byte("first")) {
				t.Fatalf("Get = %q: the store kept the caller's bytes", got)
			}
			set(CRLRecords, "AB", []byte("second"))
			if got := get(CRLRecords, "AB"); !bytes.Equal(got, []byte("second")) {
				t.Fatalf("Get after a second Set = %q", got)
			}
			if got := keys(CRLRecords); !slices.Equal(got, []string{"AB", "CD"}) {
				t.Fatalf("Keys = %v", got)
			}
			if err := s.Delete(ctx, CRLRecords, "AB"); err != nil {
				t.Fatal(err)
			}
			if get(CRLRecords, "AB") != nil || !slices.Equal(keys(CRLRecords), []string{"CD"}) {
				t.Fatal("the value is still there after Delete")
			}
			if got := get(CRLLookupRecords, "AB"); !bytes.Equal(got, []byte("1")) {
				t.Fatalf("the other namespace's value went too: %q", got)
			}
		})
	}
}

// TestDirectoryCRLStoreNames: no key leaves the directory, and a file whose
// name is no key is not listed.
func TestDirectoryCRLStoreNames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := DirectoryCRLStore{Path: t.TempDir()}
	for _, name := range []string{"", ".", "..", "../AB", "A/B", `A\B`, "AB.1", strings.Repeat("A", maxCRLKeyLength+1)} {
		if err := d.Set(ctx, CRLRecords, name, nil); !errors.Is(err, errCRLKey) {
			t.Errorf("Set %.20q: %v", name, err)
		}
		if _, err := d.Get(ctx, CRLRecords, name); !errors.Is(err, errCRLKey) {
			t.Errorf("Get %.20q: %v", name, err)
		}
		if err := d.Delete(ctx, CRLRecords, name); !errors.Is(err, errCRLKey) {
			t.Errorf("Delete %.20q: %v", name, err)
		}
		if _, err := d.Keys(ctx, CRLNamespace(name)); !errors.Is(err, errCRLKey) {
			t.Errorf("Keys %.20q: %v", name, err)
		}
	}
	if err := d.Set(ctx, CRLRecords, "AB", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Path, string(CRLRecords), "AB.123"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if keys, err := d.Keys(ctx, CRLRecords); err != nil || !slices.Equal(keys, []string{"AB"}) {
		t.Fatalf("Keys = %v, %v", keys, err)
	}
}

// TestDirectoryCRLStoreErrors: a directory that cannot be used is an error of
// each call.
func TestDirectoryCRLStoreErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d := DirectoryCRLStore{Path: file}
	if err := d.Set(ctx, CRLRecords, "AB", nil); err == nil {
		t.Error("Set under a file succeeded")
	}
	if _, err := d.Get(ctx, CRLRecords, "AB"); err == nil {
		t.Error("Get under a file succeeded")
	}
	if err := d.Delete(ctx, CRLRecords, "AB"); err == nil {
		t.Error("Delete under a file succeeded")
	}
	if _, err := d.Keys(ctx, CRLRecords); err == nil {
		t.Error("Keys under a file succeeded")
	}
}
