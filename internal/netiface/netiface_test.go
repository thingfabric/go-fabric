// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netiface

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	t.Parallel()
	host := []net.Interface{{Index: 1, Name: "lo", Flags: net.FlagUp}, {Index: 2, Name: "eth0"}}
	for _, row := range []struct {
		names []string
		want  string
	}{
		{nil, ""},
		{[]string{"eth0"}, ""}, // down
		{[]string{"eth0", "lo"}, ""},
		{[]string{"eth0", " "}, "Interfaces[1] is empty"},
		{[]string{"eth0", "eth0"}, `names "eth0" twice`},
		{[]string{"lo", "eth1"}, `no interface "eth1" (it has lo, eth0)`},
	} {
		err := check(row.names, func() ([]net.Interface, error) { return host, nil })
		if row.want == "" && err != nil || row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
			t.Errorf("%q: %v, want %q", row.names, err, row.want)
		}
	}
	if err := Check([]string{"gofabric-none0"}); err == nil || !strings.Contains(err.Error(), "gofabric-none0") {
		t.Errorf("an interface this host does not have: %v", err)
	}
	if err := check(nil, func() ([]net.Interface, error) { t.Error("the host is asked for no name"); return nil, nil }); err != nil {
		t.Error(err)
	}
}

func TestCheckWithoutTheHostsList(t *testing.T) {
	t.Parallel()
	failed := errors.New("no list")
	if err := check([]string{"eth0"}, func() ([]net.Interface, error) { return nil, failed }); !errors.Is(err, failed) {
		t.Errorf("%v, want %v", err, failed)
	}
}

// TestNamed: a zone that is an index becomes the interface's name; every other
// address stays as it is.
func TestNamed(t *testing.T) {
	t.Parallel()
	first, err := net.InterfaceByIndex(1)
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"fe80::1%1":              "fe80::1%" + first.Name,
		"fe80::1%" + first.Name:  "fe80::1%" + first.Name,
		"fe80::1%2147483647":     "fe80::1%2147483647", // the index of none
		"fe80::1%gofabric-none0": "fe80::1%gofabric-none0",
		"fe80::1":                "fe80::1",
		"192.0.2.1":              "192.0.2.1",
	} {
		if got := Named(netip.MustParseAddr(in)); got != netip.MustParseAddr(want) {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestSelect(t *testing.T) {
	t.Parallel()
	host := []net.Interface{{Index: 1, Name: "lo"}, {Index: 2, Name: "eth0"}, {Index: 3, Name: "eth1"}}
	if got := Select(nil, host); len(got) != 3 {
		t.Errorf("no names: %v", got)
	}
	if got := Select([]string{"eth1", "gone"}, host); len(got) != 1 || got[0].Name != "eth1" || host[0].Name != "lo" {
		t.Errorf("eth1: %v of %v", got, host)
	}
}

func TestDialable(t *testing.T) {
	t.Parallel()
	first, err := net.InterfaceByIndex(1)
	if err != nil {
		t.Fatal(err)
	}
	held := []string{"eth0", first.Name}
	for addr, want := range map[string]bool{
		"fe80::1%eth0":  true,
		"fe80::1%eth1":  false,
		"fe80::1%1":     true, // by index
		"fe80::1":       false,
		"fd00::1":       true,
		"2001:db8::1":   true,
		"::1":           true,
		"192.0.2.1":     true,
		"169.254.1.1":   true,
		"::ffff:a9fe:1": true,
	} {
		if got := Dialable(held, netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
		if !Dialable(nil, netip.MustParseAddr(addr)) {
			t.Errorf("%s is refused without a list", addr)
		}
	}
}
